package rtp

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/pion/dtls/v3"
	"github.com/pion/dtls/v3/pkg/crypto/selfsign"
	"github.com/pion/srtp/v3"
	"github.com/pion/transport/v4/deadline"
)

// SRTP по DTLS (RFC 5763/5764): в SDP только a=fingerprint (хэш своего сертификата) и a=setup (роль),
// ключи SRTP выводятся из DTLS-хэндшейка, который идёт по тому же UDP-сокету, что и RTP.
// Тестер по умолчанию предлагает a=setup:actpass, MSR отвечает passive, и тестер становится DTLS-клиентом.

const (
	// SRTPModeDTLS — значение опции srtp в rtp_open
	SRTPModeDTLS = "dtls"

	// FingerprintAlgo — хэш сертификата в a=fingerprint
	FingerprintAlgo = "sha-256"

	// роли из a=setup (RFC 4145)
	SetupActPass = "actpass"
	SetupActive  = "active"
	SetupPassive = "passive"

	// роли в статистике
	DTLSRoleClient = "client"
	DTLSRoleServer = "server"

	// dtlsQueueLen — сколько DTLS-датаграмм ждёт чтения в адаптере; лишние отбрасываются (pion повторит)
	dtlsQueueLen = 64

	// dtlsEarlyLen — сколько SRTP-пакетов, пришедших до окончания хэндшейка, хранится до появления ключей
	dtlsEarlyLen = 64
)

// DTLSHandshakeTimeout — сколько ждать окончания DTLS-хэндшейка; повторы пакетов делает pion сам
var DTLSHandshakeTimeout = 5 * time.Second

var (
	dtlsCertOnce sync.Once
	dtlsCert     tls.Certificate
	dtlsCertFP   string
	dtlsCertErr  error
)

// DTLSCertificate возвращает самоподписанный сертификат ECDSA P-256 процесса и его SHA-256 fingerprint
// (создаётся один раз на процесс: хэндшейку всё равно, сколько сеансов делят сертификат)
func DTLSCertificate() (tls.Certificate, string, error) {
	dtlsCertOnce.Do(func() {
		dtlsCert, dtlsCertErr = selfsign.GenerateSelfSigned()
		if dtlsCertErr != nil {
			dtlsCertErr = fmt.Errorf("dtls: сертификат: %w", dtlsCertErr)
			return
		}

		dtlsCertFP = Fingerprint(dtlsCert.Certificate[0], FingerprintAlgo)
	})

	return dtlsCert, dtlsCertFP, dtlsCertErr
}

// Fingerprint — хэш DER-сертификата в формате a=fingerprint: байты в hex верхним регистром через ':'.
// algo — sha-256 или sha-1 (без учёта регистра); для неизвестного алгоритма пустая строка
func Fingerprint(der []byte, algo string) string {
	var sum []byte

	switch strings.ToLower(algo) {
	case "sha-256":
		h := sha256.Sum256(der)
		sum = h[:]
	case "sha-1":
		h := sha1.Sum(der)
		sum = h[:]
	default:
		return ""
	}

	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}

	return strings.Join(parts, ":")
}

// ValidSetup проверяет значение a=setup, которое тестер может предложить
func ValidSetup(setup string) bool {
	switch setup {
	case SetupActPass, SetupActive, SetupPassive:
		return true
	}

	return false
}

// dtlsIsClient выбирает роль по своему и удалённому a=setup (RFC 5763 §5):
// свой active — клиент, свой passive — сервер; при своём actpass решает удалённая сторона:
// passive — мы клиент, active или отсутствие a=setup (по RFC 4145 это active) — мы сервер,
// actpass (так отвечать нельзя, но тогда отвечающий выбирает active) — мы клиент
func dtlsIsClient(local, remote string) bool {
	switch local {
	case SetupActive:
		return true
	case SetupPassive:
		return false
	}

	switch strings.ToLower(remote) {
	case SetupActive, "":
		return false
	}

	return true
}

// isDTLSPacket — первый байт датаграммы из диапазона DTLS по RFC 7983 (20–63); RTP/RTCP — 128–191
func isDTLSPacket(b []byte) bool {
	return len(b) > 0 && b[0] >= 20 && b[0] <= 63
}

// dtlsPacketConn — адаптер net.PacketConn для pion/dtls поверх UDP-сокета сеанса:
// читает DTLS-датаграммы, которые ему перекладывает receiveLoop, пишет прямо в сокет сеанса.
// Второй сокет на тот же порт не открывается.
type dtlsPacketConn struct {
	udp    *net.UDPConn
	in     chan dtlsDatagram
	closed chan struct{}
	once   sync.Once
	rd     *deadline.Deadline
}

type dtlsDatagram struct {
	data []byte
	from net.Addr
}

func newDTLSPacketConn(udp *net.UDPConn) *dtlsPacketConn {
	return &dtlsPacketConn{
		udp:    udp,
		in:     make(chan dtlsDatagram, dtlsQueueLen),
		closed: make(chan struct{}),
		rd:     deadline.New(),
	}
}

// deliver кладёт копию датаграммы в очередь чтения; при переполненной очереди датаграмма теряется
func (c *dtlsPacketConn) deliver(data []byte, from net.Addr) {
	d := dtlsDatagram{data: append([]byte(nil), data...), from: from}

	select {
	case <-c.closed:
	case c.in <- d:
	default:
	}
}

// dtlsTimeout — ошибка истёкшего срока чтения (её ждёт pion при отмене контекста)
type dtlsTimeout struct{}

func (dtlsTimeout) Error() string   { return "dtls: i/o timeout" }
func (dtlsTimeout) Timeout() bool   { return true }
func (dtlsTimeout) Temporary() bool { return true }

func (c *dtlsPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	select {
	case <-c.closed:
		return 0, nil, net.ErrClosed
	case <-c.rd.Done():
		return 0, nil, dtlsTimeout{}
	case d := <-c.in:
		return copy(p, d.data), d.from, nil
	}
}

func (c *dtlsPacketConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	default:
	}

	return c.udp.WriteTo(p, addr)
}

func (c *dtlsPacketConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

func (c *dtlsPacketConn) LocalAddr() net.Addr { return c.udp.LocalAddr() }

func (c *dtlsPacketConn) SetDeadline(t time.Time) error {
	c.rd.Set(t)
	return nil
}

func (c *dtlsPacketConn) SetReadDeadline(t time.Time) error {
	c.rd.Set(t)
	return nil
}

// SetWriteDeadline не нужен: запись в UDP не блокируется
func (c *dtlsPacketConn) SetWriteDeadline(time.Time) error { return nil }

// dtlsSession — DTLS-часть сеанса: адаптер, результат хэндшейка и контексты SRTP
type dtlsSession struct {
	setup  string // свой a=setup из offer
	pc     *dtlsPacketConn
	client bool

	remoteAlgo string // a=fingerprint удалённой стороны
	remoteFP   string

	ready    chan struct{} // закрывается, когда хэндшейк закончился (успешно или нет)
	finished chan struct{} // закрывается, когда горутина хэндшейка вышла и DTLS-соединение закрыто

	// заполняются до close(ready)
	tx, rx      *srtp.Context
	err         error
	handshakeMs float64
}

// verifyFingerprint сверяет сертификат пира с a=fingerprint из SDP удалённой стороны (без учёта регистра)
func (d *dtlsSession) verifyFingerprint(rawCerts [][]byte, _ [][]*x509.Certificate) error {
	if len(rawCerts) == 0 {
		return errors.New("dtls: удалённая сторона не предъявила сертификат")
	}

	got := Fingerprint(rawCerts[0], d.remoteAlgo)
	if !strings.EqualFold(got, d.remoteFP) {
		return fmt.Errorf("dtls: fingerprint сертификата удалённой стороны %s не совпадает с a=fingerprint из SDP %s", got, d.remoteFP)
	}

	return nil
}

// handshake проводит DTLS-хэндшейк и выводит ключи SRTP (RFC 5764 §4.2). Отменяется закрытием stop.
// Возвращает установленное соединение (его нужно закрыть по окончании сеанса).
func (d *dtlsSession) handshake(remote net.Addr, stop <-chan struct{}) (*dtls.Conn, error) {
	cert, _, err := DTLSCertificate()
	if err != nil {
		return nil, err
	}

	cfg := &dtls.Config{
		Certificates:           []tls.Certificate{cert},
		SRTPProtectionProfiles: []dtls.SRTPProtectionProfile{dtls.SRTP_AES128_CM_HMAC_SHA1_80},
		// OpenSSL MSR поддерживает extended master secret (RFC 7627), его и требуем
		ExtendedMasterSecret: dtls.RequireExtendedMasterSecret,
		// сертификаты самоподписанные: цепочку не проверяем, сверяем fingerprint с SDP
		InsecureSkipVerify:    true,
		VerifyPeerCertificate: d.verifyFingerprint,
		// MSR-клиент всегда предъявляет сертификат; без него не с чем сверять a=fingerprint
		ClientAuth: dtls.RequireAnyClientCert,
	}

	var conn *dtls.Conn

	if d.client {
		conn, err = dtls.Client(d.pc, remote, cfg)
	} else {
		conn, err = dtls.Server(d.pc, remote, cfg)
	}

	if err != nil {
		return nil, fmt.Errorf("dtls: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), DTLSHandshakeTimeout)
	defer cancel()

	go func() {
		select {
		case <-stop:
			cancel()
		case <-ctx.Done():
		}
	}()

	if err := conn.HandshakeContext(ctx); err != nil {
		conn.Close()

		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("dtls: хэндшейк не завершился за %v (роль %s): %w", DTLSHandshakeTimeout, d.role(), err)
		}

		return nil, fmt.Errorf("dtls: хэндшейк (роль %s): %w", d.role(), err)
	}

	profile, ok := conn.SelectedSRTPProtectionProfile()
	if !ok || profile != dtls.SRTP_AES128_CM_HMAC_SHA1_80 {
		conn.Close()
		return nil, fmt.Errorf("dtls: удалённая сторона не согласовала профиль SRTP %s (use_srtp: %v, %#x)", SRTPSuite, ok, uint16(profile))
	}

	state, ok := conn.ConnectionState()
	if !ok {
		conn.Close()
		return nil, errors.New("dtls: нет состояния соединения после хэндшейка")
	}

	keys := srtp.Config{Profile: srtp.ProtectionProfileAes128CmHmacSha1_80}
	if err := keys.ExtractSessionKeysFromDTLS(&state, d.client); err != nil {
		conn.Close()
		return nil, fmt.Errorf("dtls: ключи SRTP: %w", err)
	}

	// клиент шифрует client_write_key, сервер — server_write_key; ExtractSessionKeysFromDTLS уже разложил их по ролям
	tx, err := srtp.CreateContext(keys.Keys.LocalMasterKey, keys.Keys.LocalMasterSalt, keys.Profile)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("dtls: srtp tx: %w", err)
	}

	rx, err := srtp.CreateContext(keys.Keys.RemoteMasterKey, keys.Keys.RemoteMasterSalt, keys.Profile)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("dtls: srtp rx: %w", err)
	}

	d.tx, d.rx = tx, rx

	return conn, nil
}

func (d *dtlsSession) role() string {
	if d.client {
		return DTLSRoleClient
	}

	return DTLSRoleServer
}

// keysReady сообщает, закончился ли хэндшейк (после этого tx/rx/err можно читать без блокировки)
func (d *dtlsSession) keysReady() bool {
	select {
	case <-d.ready:
		return true
	default:
		return false
	}
}
