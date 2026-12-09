package rtp

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/srtp/v3"

	"tester_mm/internal/sdp"
)

const (
	// DefaultPTime — длительность пакета в мс, если ни предложение, ни ответ её не задали
	DefaultPTime = 20

	// DefaultToneHz — частота тона в потоке по умолчанию
	DefaultToneHz = 440

	// maxSilenceFill — сколько тишины вставлять в запись на месте потерянных пакетов (в секундах)
	maxSilenceFill = 1

	// maxDropout — скачок номера пакета вперёд, после которого источник считается новым (RFC 3550, A.1)
	maxDropout = 3000

	// maxMisorder — на сколько пакет может отстать, чтобы считаться перепутанным, а не новым источником
	maxMisorder = 100

	// behindLimit — если отправка отстала от расписания больше чем на это время, расписание начинается заново
	behindLimit = time.Second
)

// Factory выдаёт сокеты: свободные порты берутся из заданного диапазона. Безопасна для параллельного использования.
type Factory struct {
	ip      string
	portMin int
	portMax int

	mu   sync.Mutex
	next int

	// учёт потоков для Totals: идущие сейчас и накопленный итог остановленных
	statsMu sync.Mutex
	live    map[*Session]struct{}
	closed  Totals
}

// NewFactory проверяет настройки и создаёт фабрику. Порты выдаются чётные, как принято для RTP.
func NewFactory(ip string, portMin, portMax int) (*Factory, error) {
	if net.ParseIP(ip) == nil {
		return nil, fmt.Errorf("rtp: неверный ip %q", ip)
	}

	if portMin < 1 || portMax > 65535 || portMin > portMax {
		return nil, fmt.Errorf("rtp: неверный диапазон портов %d-%d (ожидается 1-65535, min <= max)", portMin, portMax)
	}

	start := portMin
	if start%2 != 0 {
		start++
	}

	return &Factory{ip: ip, portMin: portMin, portMax: portMax, next: start}, nil
}

// RandomizeStart начинает выдачу портов со случайного чётного порта диапазона, а не с его начала.
// Нужно, чтобы новый запуск тестера не попадал на порты предыдущего: MM какое-то время может продолжать слать RTP
// на порты уже удалённых каналов, и тогда на тот же порт приходит лишний поток.
func (f *Factory) RandomizeStart() {
	first := f.portMin
	if first%2 != 0 {
		first++
	}

	count := (f.portMax-first)/2 + 1
	if count < 1 {
		return
	}

	f.mu.Lock()
	f.next = first + 2*rand.Intn(count)
	f.mu.Unlock()
}

// IP — адрес, который используется, если он не задан при открытии
func (f *Factory) IP() string { return f.ip }

// OpenOptions — параметры нового сеанса
type OpenOptions struct {
	IP     string  // локальный адрес; пусто — адрес фабрики
	Port   int     // 0 — взять свободный из диапазона
	Codecs []Codec // что предлагать в SDP, по убыванию предпочтения; пусто — DefaultOffer
	DTMFPT int     // payload type telephone-event в SDP; 0 — DefaultDTMFPT
	PTime  int     // мс; 0 — DefaultPTime
	Offer  string  // готовый SDP вместо собранного (порт и адрес в нём должны совпадать с IP и Port)
	// SRTP: "" — обычный RTP; "sdes" — SRTP AES_CM_128_HMAC_SHA1_80, свой ключ уходит в offer строкой a=crypto;
	// "dtls" — DTLS-SRTP: в offer a=fingerprint своего сертификата и a=setup, ключи выводятся из DTLS-хэндшейка
	SRTP string
	// DTLSSetup — свой a=setup при SRTP "dtls": actpass, active или passive. По умолчанию actpass в своём offer
	// и active в ответе на offer (RFC 5763 §5); actpass в ответе — заведомо неверный ответ (MM должен отказать)
	DTLSSetup string
	// AnswerTo — SDP-offer удалённой стороны, на который тестер отвечает; пусто — тестер сам offerer.
	// Свой SDP тогда — ответ: профиль m-строки из offer (если Transport пуст); при SRTP "sdes" a=crypto с тегом
	// строки AES_CM_128_HMAC_SHA1_80 из offer и своим ключом; при "dtls" свой a=fingerprint и a=setup
	// (offer обязан содержать a=fingerprint); без SRTP — ответ без крипто-атрибутов.
	AnswerTo string
	// Transport — профиль m-строки своего SDP (sdp.Transports); пусто — RTP/AVP, а при AnswerTo — профиль offer
	Transport string
	// AnswerMangle — порча ответа на offer для негативных проверок (Mangles); только вместе с AnswerTo
	AnswerMangle string
	// CapNeg — свой offer по RFC 5939 (только при SRTP, без AnswerTo и Transport): основная конфигурация RTP/AVP
	// без крипто, SRTP — в a=tcap (RTP/SAVP для sdes, UDP/TLS/RTP/SAVP для dtls), a=acap и a=pcfg:1
	CapNeg bool
	// SessionCReq и CReq — строки a=creq своего offer (RFC 5939 §3.3.2) уровня сессии и аудио, значения как есть
	SessionCReq []string
	CReq        []string
	// CryptoKeyParams — lifetime и MKI после своего ключа в своём offer при SRTP "sdes" (sdp.CryptoLine.KeyParams);
	// CryptoFirst — строки a=crypto как есть перед своей (sdp.Offer.CryptoFirst). Только без AnswerTo и CapNeg
	CryptoKeyParams string
	CryptoFirst     []string
	// DTLSSessionLevel — свои a=fingerprint и a=setup на уровне сессии (sdp.Offer.DTLSSessionLevel), только при
	// SRTP "dtls"; ACapSessionLevel — a=acap своего offer RFC 5939 на уровне сессии, только с CapNeg
	DTLSSessionLevel bool
	ACapSessionLevel bool
}

var sessionCounter atomic.Uint64

// Open занимает UDP-порт и возвращает сеанс. Поток не идёт, пока не вызван Start.
func (f *Factory) Open(opts OpenOptions) (*Session, error) {
	ip := opts.IP
	if ip == "" {
		ip = f.ip
	}

	if net.ParseIP(ip) == nil {
		return nil, fmt.Errorf("rtp: неверный ip %q", ip)
	}

	ptime := opts.PTime
	if ptime == 0 {
		ptime = DefaultPTime
	}

	if ptime < 1 || ptime > 200 {
		return nil, fmt.Errorf("rtp: ptime %d вне диапазона 1-200 мс", ptime)
	}

	codecs := opts.Codecs
	if len(codecs) == 0 {
		codecs = DefaultOffer
	}

	var (
		srtpKey    string
		cryptoList []sdp.CryptoLine
		dtlsS      *dtlsSession
		localFP    string
		answerTo   *sdp.Media
	)

	if opts.SRTP != SRTPModeDTLS && opts.DTLSSetup != "" {
		return nil, errors.New("rtp: dtls_setup задаётся только вместе с srtp = \"dtls\"")
	}

	if opts.Offer != "" && (opts.SRTP != "" || opts.AnswerTo != "" || opts.Transport != "") {
		return nil, errors.New("rtp: srtp, offer и transport нельзя сочетать с готовым SDP")
	}

	if err := checkCapNeg(opts); err != nil {
		return nil, err
	}

	if opts.AnswerTo != "" {
		var err error

		if answerTo, err = offerAudio(opts.AnswerTo); err != nil {
			return nil, err
		}
	}

	if err := checkMangle(opts.AnswerMangle, opts.SRTP, answerTo != nil); err != nil {
		return nil, err
	}

	// offer RFC 5939 (a=pcfg) и ответ с SRTP: выбираем потенциальную конфигурацию SRTP, дальше отвечаем на неё
	// (профиль m-строки — из a=tcap, крипто удалённой стороны — из a=acap) и добавляем a=acfg (RFC 5939 §3.6.2)
	var (
		choice *capChoice
		acfg   []string
	)

	if answerTo != nil && opts.SRTP != "" && len(answerTo.PCfg) > 0 {
		var (
			derived *sdp.Media
			err     error
		)

		if choice, derived, err = chooseCapConfig(answerTo, opts.SRTP); err != nil {
			return nil, err
		}

		acfg = acfgLines(answerTo, choice, opts.AnswerMangle)
		answerTo = derived
	} else if isACfgMangle(opts.AnswerMangle) {
		return nil, fmt.Errorf("rtp: answer_mangle %q: в offer нет a=pcfg (RFC 5939)", opts.AnswerMangle)
	}

	transport, err := chooseTransport(opts.Transport, answerTo)
	if err != nil {
		return nil, err
	}

	switch opts.SRTP {
	case "":
	case SRTPModeSDES:
		if srtpKey, err = GenSDESKey(); err != nil {
			return nil, err
		}

		// при своём offer — строка с тегом 1, при ответе — тег выбранной строки из offer (или испорченный)
		cryptoList = []sdp.CryptoLine{{Tag: sdesTag, Suite: SRTPSuite, KeyB64: srtpKey, KeyParams: opts.CryptoKeyParams}}

		if answerTo != nil {
			if cryptoList, err = sdesAnswerLines(answerTo, srtpKey, opts.AnswerMangle); err != nil {
				return nil, err
			}
		}
	case SRTPModeDTLS:
		if answerTo != nil && answerTo.Fingerprint == "" {
			return nil, errors.New("rtp: в offer нет a=fingerprint, ответить DTLS-SRTP нельзя")
		}

		setup := opts.DTLSSetup
		if setup == "" {
			setup = SetupActPass

			if answerTo != nil {
				setup = SetupActive
			}
		}

		if !ValidSetup(setup) {
			return nil, fmt.Errorf("rtp: dtls_setup: %q, допустимо %s, %s или %s", setup, SetupActPass, SetupActive, SetupPassive)
		}

		if _, localFP, err = DTLSCertificate(); err != nil {
			return nil, err
		}

		dtlsS = &dtlsSession{setup: setup}
	default:
		return nil, fmt.Errorf("rtp: srtp: неизвестный режим %q (поддерживаются %q и %q)", opts.SRTP, SRTPModeSDES, SRTPModeDTLS)
	}

	var payloads []sdp.PayloadCodec

	if opts.Offer == "" {
		var err error

		if payloads, err = assignPayloadTypes(codecs, opts.DTMFPT); err != nil {
			return nil, fmt.Errorf("rtp: %w", err)
		}
	}

	var conn *net.UDPConn

	if opts.Port != 0 {
		conn, err = listenUDP(ip, opts.Port)
		if err != nil {
			return nil, fmt.Errorf("rtp: порт %d занят или недоступен: %w", opts.Port, err)
		}
	} else {
		conn, err = f.listenFree(ip)
		if err != nil {
			return nil, err
		}
	}

	session := &Session{
		id:        strconv.FormatUint(sessionCounter.Add(1), 10),
		conn:      conn,
		ip:        ip,
		port:      conn.LocalAddr().(*net.UDPAddr).Port,
		ptime:     ptime,
		done:      make(chan struct{}),
		dtmfJobs:  make(chan *dtmfJob),
		dtmfPT:    -1,
		srtpKey:   srtpKey,
		dtls:      dtlsS,
		transport: transport,
		answerer:  answerTo != nil,
		capChoice: choice,
		// ответ RTP/AVP без a=acfg на offer RFC 5939 — ответ на основную конфигурацию: открытый RTP,
		// свои a=crypto/a=fingerprint в нём удалённая сторона игнорирует (RFC 4568 §6)
		capPlain: choice != nil && len(acfg) == 0 && sdp.IsAVP(transport),
	}

	session.owner = f
	f.track(session)

	if opts.Offer == "" {
		session.offered = codecs
	}

	session.offer = opts.Offer
	session.plainOffer = opts.Offer

	if session.offer == "" {
		offer := sdp.Offer{IP: ip, Port: session.port, Codecs: payloads, PTime: ptime}

		// тот же порт и кодеки без крипто, RTP/AVP, версия o= на 1 больше: re-INVITE без шифрования
		plain := offer
		plain.Version = 1
		session.plainOffer = plain.String()

		offer.Transport = transport
		offer.Crypto = cryptoList
		offer.CryptoFirst = opts.CryptoFirst
		offer.DTLSSessionLevel = opts.DTLSSessionLevel
		offer.ACapSessionLevel = opts.ACapSessionLevel

		if dtlsS != nil {
			// a=crypto в DTLS-SDP не кладём: MM при наличии a=crypto выбирает SDES (а при UDP/TLS/RTP/SAVP отказывает)
			offer.FingerprintAlgo = FingerprintAlgo
			offer.Fingerprint = localFP
			offer.Setup = dtlsS.setup

			switch opts.AnswerMangle {
			case MangleNoFingerprint:
				offer.FingerprintAlgo, offer.Fingerprint = "", ""
			case MangleNoSetup:
				offer.Setup = ""
			case MangleFingerprintWrong:
				offer.Fingerprint = wrongFingerprint(localFP)
			}
		}

		offer.ACfg = acfg
		offer.SessionCReq = opts.SessionCReq
		offer.CReq = opts.CReq

		if opts.CapNeg {
			offer.CapTransport = sdp.TransportSAVP

			if dtlsS != nil {
				offer.CapTransport = sdp.TransportTLSSAVP
			}
		}

		session.offer = offer.String()
	}

	return session, nil
}

// checkCapNeg проверяет параметры своего offer RFC 5939: CapNeg — только при SRTP в своём offer RTP/AVP,
// a=creq — только в offer RFC 5939
func checkCapNeg(opts OpenOptions) error {
	if (opts.CryptoKeyParams != "" || len(opts.CryptoFirst) > 0) && (opts.SRTP != SRTPModeSDES || opts.AnswerTo != "" || opts.CapNeg) {
		return errors.New("rtp: crypto_key_params и crypto_first задаются только для своего offer с srtp = \"sdes\" без capneg")
	}

	if opts.DTLSSessionLevel && opts.SRTP != SRTPModeDTLS {
		return errors.New("rtp: dtls_session_level задаётся только вместе с srtp = \"dtls\"")
	}

	if opts.ACapSessionLevel && !opts.CapNeg {
		return errors.New("rtp: acap_session_level задаётся только вместе с capneg = true")
	}

	if (len(opts.CReq) > 0 || len(opts.SessionCReq) > 0) && !opts.CapNeg {
		return errors.New("rtp: creq и session_creq задаются только вместе с capneg = true")
	}

	if !opts.CapNeg {
		return nil
	}

	if opts.SRTP == "" || opts.AnswerTo != "" || opts.Offer != "" || (opts.Transport != "" && !sdp.IsAVP(opts.Transport)) {
		return errors.New("rtp: capneg — только для своего offer RTP/AVP с srtp = \"sdes\" или \"dtls\"")
	}

	return nil
}

// assignPayloadTypes раздаёт payload type: статические — как положено кодеку, telephone-event — заданный, остальные — с 96
func assignPayloadTypes(codecs []Codec, dtmfPT int) ([]sdp.PayloadCodec, error) {
	if dtmfPT == 0 {
		dtmfPT = DefaultDTMFPT
	}

	if dtmfPT < 1 || dtmfPT > 127 {
		return nil, fmt.Errorf("payload type telephone-event %d вне диапазона 1-127", dtmfPT)
	}

	assigned := make([]int, len(codecs))
	used := map[int]string{}
	seen := map[Codec]bool{}

	for i, c := range codecs {
		if seen[c] {
			return nil, fmt.Errorf("кодек %s указан дважды", c)
		}

		seen[c] = true

		pt := c.StaticPT
		if c.kind == kindEvent {
			pt = dtmfPT
		}

		assigned[i] = pt

		if pt < 0 {
			continue
		}

		if other, taken := used[pt]; taken {
			return nil, fmt.Errorf("payload type %d нужен и для %s, и для %s", pt, other, c)
		}

		used[pt] = c.String()
	}

	next := 96

	for i, c := range codecs {
		if assigned[i] >= 0 {
			continue
		}

		for used[next] != "" {
			next++
		}

		if next > 127 {
			return nil, fmt.Errorf("не хватило динамических payload type для %s", c)
		}

		assigned[i] = next
		used[next] = c.String()
	}

	payloads := make([]sdp.PayloadCodec, len(codecs))

	for i, c := range codecs {
		payloads[i] = sdp.PayloadCodec{
			PayloadType: assigned[i],
			Codec:       sdp.Codec{Name: c.Name, ClockRate: c.ClockRate, Channels: c.Channels},
		}

		if c.kind == kindEvent {
			// 0-16: вместе с цифрами объявляем flash (событие 16), иначе MM/MSR может его не принять
			payloads[i].Fmtp = "0-16"
		}
	}

	return payloads, nil
}

func listenUDP(ip string, port int) (*net.UDPConn, error) {
	return net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP(ip), Port: port})
}

// listenFree перебирает чётные порты диапазона по кругу, пока не найдёт свободный
func (f *Factory) listenFree(ip string) (*net.UDPConn, error) {
	count := (f.portMax-f.portMin)/2 + 1

	for attempt := 0; attempt < count; attempt++ {
		f.mu.Lock()
		port := f.next

		f.next += 2
		if f.next > f.portMax {
			f.next = f.portMin
			if f.next%2 != 0 {
				f.next++
			}
		}
		f.mu.Unlock()

		if port > f.portMax {
			continue
		}

		if conn, err := listenUDP(ip, port); err == nil {
			return conn, nil
		}
	}

	return nil, fmt.Errorf("rtp: нет свободных портов в диапазоне %d-%d (адрес %s)", f.portMin, f.portMax, ip)
}

// StartOptions — параметры запуска потока
type StartOptions struct {
	RemoteSDP   string  // ответ MM: оттуда берутся адрес, порт, кодек, payload type и ptime
	Host        string  // принудительный адрес получателя вместо адреса из SDP
	DefaultHost string  // адрес, если в SDP его нет или он 0.0.0.0
	ToneHz      float64 // частота тона (целое число Гц); 0 — тишина; отрицательное — DefaultToneHz
	File        string  // WAV-файл, который играется по кругу вместо тона (если задан, ToneHz игнорируется)
	Record      string  // файл WAV для записи принятого звука; {id} заменяется номером сеанса
	NoSend      bool    // только принимать
}

// Stats — счётчики сеанса
type Stats struct {
	Codec       string  `json:"codec"`
	Local       string  `json:"local"`
	Remote      string  `json:"remote"`
	DurationSec float64 `json:"duration_sec"`

	SentPackets uint64 `json:"sent_packets"`
	SentBytes   uint64 `json:"sent_bytes"`

	ReceivedPackets uint64  `json:"received_packets"`
	ReceivedBytes   uint64  `json:"received_bytes"`
	LostPackets     uint64  `json:"lost_packets"`
	LossPercent     float64 `json:"loss_percent"`
	OutOfOrder      uint64  `json:"out_of_order_packets"`
	Duplicates      uint64  `json:"duplicate_packets"`
	JitterMs        float64 `json:"jitter_ms"`

	// DTMFSent — цифры, отправленные rtp_dtmf; DTMFReceived — принятые события; DTMFPackets — принятые пакеты событий
	DTMFSent     string `json:"dtmf_sent"`
	DTMFReceived string `json:"dtmf_received"`
	DTMFPackets  uint64 `json:"dtmf_packets"`

	// Sources — сколько разных SSRC присылало пакеты на этот порт (больше одного — на порт идёт чужой или перезапущенный поток)
	Sources int `json:"sources"`

	// OtherPayloadPackets — пакеты с неизвестным payload type; в потерях и счётчиках выше не участвуют.
	// OtherPayloadTypes — их разбивка по payload type: "101×1330"
	OtherPayloadPackets uint64 `json:"other_payload_packets"`
	OtherPayloadTypes   string `json:"other_payload_types"`
	// BadPackets — датаграммы, не являющиеся RTP
	BadPackets uint64 `json:"bad_packets"`

	// SRTP — профиль шифрования (AES_CM_128_HMAC_SHA1_80) или пусто, если поток без шифрования.
	// SRTPReceivedPackets — успешно расшифрованные датаграммы; SRTPFailedPackets — не прошедшие расшифровку
	// или проверку подлинности (например, открытый RTP или чужой ключ): такие пакеты отбрасываются
	SRTP                string `json:"srtp"`
	SRTPReceivedPackets uint64 `json:"srtp_received_packets"`
	SRTPFailedPackets   uint64 `json:"srtp_failed_packets"`
	// SRTPKeying — способ обмена ключами: "sdes", "dtls" или пусто без SRTP.
	// При DTLS поле srtp заполняется только после успешного хэндшейка
	SRTPKeying string `json:"srtp_keying"`
	// DTLSRole — роль тестера в DTLS-хэндшейке (client или server); DTLSHandshakeMs — длительность хэндшейка
	// от rtp_start; DTLSError — причина, по которой хэндшейк не удался (пусто, если удался или ещё идёт)
	DTLSRole        string  `json:"dtls_role"`
	DTLSHandshakeMs float64 `json:"dtls_handshake_ms"`
	DTLSError       string  `json:"dtls_error"`
}

// source — состояние приёма от одного SSRC
type source struct {
	ssrc     uint32
	base     uint32 // первый номер пакета
	maxSeq   uint16
	cycles   uint32 // старшие 16 бит расширенного номера
	received uint64 // все принятые пакеты источника, и звук, и события
}

// Session — один RTP-поток: сокет, отправка и приём
type Session struct {
	id    string
	owner *Factory // фабрика, в чьих итогах учитывается поток
	conn  *net.UDPConn
	ip    string
	port  int
	ptime int
	offer string
	// plainOffer — тот же SDP без крипто (см. PlainOffer)
	plainOffer string
	// transport — профиль m-строки своего SDP; answerer — сеанс отвечает на offer удалённой стороны
	transport string
	answerer  bool
	// capChoice — выбранная потенциальная конфигурация offer RFC 5939 (nil — offer без a=pcfg или ответ без SRTP);
	// capPlain — ответ RTP/AVP без a=acfg на такой offer: поток открытый
	capChoice *capChoice
	capPlain  bool

	done     chan struct{}
	dtmfJobs chan *dtmfJob
	wg       sync.WaitGroup

	sentPackets atomic.Uint64
	sentBytes   atomic.Uint64

	mu      sync.Mutex
	started bool
	stopped bool
	sending bool
	final   Stats

	offered []Codec // кодеки, которые сеанс сам предложил в rtp_open; пусто, если SDP задан готовым

	// SRTP (SDES): srtpKey — свой ключ из offer (пусто — без шифрования); контексты создаются в Start.
	// srtpTx используется только горутиной отправки, srtpRx — только горутиной приёма
	srtpKey      string
	srtpTx       *srtp.Context
	srtpRx       *srtp.Context
	srtpRxTag    int
	remoteCrypto bool // удалённая сторона прислала a=crypto, а у нас SRTP выключен: поток идёт без шифрования
	srtpFallback bool // SRTP предложен в offer RTP/AVP, ответ без крипто: поток идёт без шифрования

	// DTLS-SRTP: nil, если srtp не "dtls". srtpTx/srtpRx при DTLS выставляет горутина хэндшейка до закрытия
	// dtls.ready; горутины отправки и приёма читают их только после этого
	dtls *dtlsSession

	// заполняется в Start
	codec      Codec
	audioPT    uint8
	dtmfPT     int // -1, если в ответе нет telephone-event
	remote     *net.UDPAddr
	startedAt  time.Time
	recorder   *wavWriter
	recordPath string
	decoder    Decoder
	pcm        []int16

	// приём
	src          *source
	ssrcSeen     map[uint32]struct{}
	otherPT      map[uint8]uint64
	lostBefore   uint64
	jitter       float64
	firstArrival time.Time
	firstTS      uint32
	prevTransit  float64
	haveTransit  bool
	recNext      uint32
	recInit      bool
	recErr       error
	lastEventTS  uint32
	haveEvent    bool
	dtmfSent     strings.Builder
	stats        Stats
}

// ID — номер сеанса, уникальный в процессе
func (s *Session) ID() string { return s.id }

// IP — локальный адрес
func (s *Session) IP() string { return s.ip }

// Port — локальный порт
func (s *Session) Port() int { return s.port }

// Offer — SDP, который нужно отправить MM (offer или, если сеанс отвечает на offer, answer)
func (s *Session) Offer() string { return s.offer }

// PlainOffer — SDP того же порта и кодеков без a=crypto, a=fingerprint и a=setup, профиль RTP/AVP, версия o= 1:
// re-INVITE без шифрования. Для готового SDP — он сам
func (s *Session) PlainOffer() string { return s.plainOffer }

// Transport — профиль m-строки своего SDP
func (s *Session) Transport() string { return s.transport }

// RecordPath — файл, в который идёт запись (с подставленным номером сеанса); пусто, если записи нет
func (s *Session) RecordPath() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.recordPath
}

// ErrHostRequired — в ответе нет пригодного адреса и его нужно задать явно
var ErrHostRequired = errors.New("в SDP нет адреса получателя (пусто или 0.0.0.0): задайте host")

// Start разбирает ответ MM и запускает отправку и приём
func (s *Session) Start(opts StartOptions) error {
	desc, err := sdp.Parse(opts.RemoteSDP)
	if err != nil {
		return err
	}

	audio, err := desc.Audio()
	if err != nil {
		return err
	}

	if audio.Port == 0 {
		return errors.New("rtp: MM отклонил аудио-поток (порт 0 в SDP)")
	}

	codec, payloadType, err := chooseCodecFor(audio, s.offered)
	if err != nil {
		return err
	}

	dtmfPT := chooseEventPT(audio, codec)

	var (
		srtpTx, srtpRx *srtp.Context
		rxCrypto       sdp.CryptoLine
	)

	// best-effort SRTP: свой offer RTP/AVP с крипто, а ответ без него — открытый RTP на том же порту
	// (RFC 3264: answerer без SRTP игнорирует a=crypto/a=fingerprint; так отвечает MM при srtp disabled)
	fallback := s.bestEffortFallback(audio)

	// ответ на offer RFC 5939 с выбранной конфигурацией SRTP: крипто удалённой стороны — из её a=acap
	if s.answerer && s.capChoice != nil && !fallback {
		derived, err := audio.WithCapConfig(s.capChoice.tcap, s.capChoice.acaps)
		if err != nil {
			return fmt.Errorf("rtp: offer RFC 5939: %w", err)
		}

		audio = &derived
	}

	if s.srtpKey != "" && !fallback {
		if srtpRx, rxCrypto, err = NewSRTPFromCrypto(audio.Crypto, SRTPSuite); err != nil {
			return fmt.Errorf("rtp: %w", err)
		}

		if srtpTx, err = NewSRTPContext(s.srtpKey); err != nil {
			return fmt.Errorf("rtp: свой ключ: %w", err)
		}
	}

	if s.dtls != nil && !fallback {
		if audio.Fingerprint == "" {
			return errors.New("rtp: dtls: в SDP удалённой стороны нет a=fingerprint")
		}

		if Fingerprint(nil, audio.FingerprintAlgo) == "" {
			return fmt.Errorf("rtp: dtls: алгоритм a=fingerprint %q не поддерживается (нужен sha-256 или sha-1)", audio.FingerprintAlgo)
		}
	}

	host := opts.Host
	if host == "" {
		host = audio.Addr
	}

	if host == "" || host == "0.0.0.0" {
		host = opts.DefaultHost
	}

	if host == "" || host == "0.0.0.0" {
		return ErrHostRequired
	}

	remote, err := net.ResolveUDPAddr("udp4", net.JoinHostPort(host, strconv.Itoa(audio.Port)))
	if err != nil {
		return fmt.Errorf("rtp: адрес получателя %s:%d: %w", host, audio.Port, err)
	}

	ptime := s.ptime
	if audio.PTime > 0 {
		ptime = audio.PTime
	}

	if _, err := codec.PayloadBytes(ptime); err != nil {
		return fmt.Errorf("rtp: %w", err)
	}

	send := !opts.NoSend && audio.Direction != "sendonly" && audio.Direction != "inactive"

	toneHz := DefaultToneHz

	if opts.ToneHz >= 0 {
		if opts.ToneHz != math.Trunc(opts.ToneHz) {
			return fmt.Errorf("rtp: частота тона должна быть целым числом Гц, получено %v", opts.ToneHz)
		}

		toneHz = int(opts.ToneHz)
	}

	var loop *frameLoop

	if send {
		if opts.File != "" {
			loop, err = fileLoop(codec, ptime, opts.File)
		} else {
			loop, err = toneLoop(codec, ptime, toneHz)
		}

		if err != nil {
			return fmt.Errorf("rtp: %w", err)
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.stopped {
		return errors.New("rtp: сеанс уже остановлен")
	}

	if s.started {
		return errors.New("rtp: сеанс уже запущен")
	}

	if opts.Record != "" {
		path := strings.ReplaceAll(opts.Record, "{id}", s.id)

		s.recorder, err = createWAV(path, codec.SampleRate, codec.Channels)
		if err != nil {
			return err
		}

		s.recordPath = path
		s.decoder = codec.NewDecoder()
	}

	s.started = true
	s.sending = send
	s.codec = codec
	s.audioPT = uint8(payloadType)
	s.dtmfPT = dtmfPT
	s.remote = remote
	s.startedAt = time.Now()
	s.ptime = ptime
	s.stats = Stats{
		Codec:  codec.String(),
		Local:  s.conn.LocalAddr().String(),
		Remote: remote.String(),
	}

	s.srtpTx = srtpTx
	s.srtpRx = srtpRx
	s.remoteCrypto = srtpRx == nil && len(audio.Crypto) > 0
	s.srtpFallback = fallback

	if fallback {
		// DTLS-хэндшейка не будет: сеанс работает как открытый
		s.dtls = nil
	}

	if srtpRx != nil {
		s.stats.SRTP = SRTPSuite
		s.stats.SRTPKeying = SRTPModeSDES
		s.srtpRxTag = rxCrypto.Tag
	}

	if d := s.dtls; d != nil {
		s.remoteCrypto = false
		d.remoteAlgo = audio.FingerprintAlgo
		d.remoteFP = audio.Fingerprint
		d.client = dtlsIsClient(d.setup, audio.Setup)
		d.pc = newDTLSPacketConn(s.conn)
		d.ready = make(chan struct{})
		d.finished = make(chan struct{})
		s.stats.SRTPKeying = SRTPModeDTLS
		s.stats.DTLSRole = d.role()
	}

	s.wg.Add(1)
	go s.receiveLoop()

	if s.dtls != nil {
		// хэндшейк в фоне: rtp_start не ждёт его, иначе два сеанса одного сценария не смогли бы договориться друг с другом
		s.wg.Add(1)
		go s.runDTLS(remote)
	}

	if send {
		s.wg.Add(1)
		go s.sendLoop(loop)
	}

	return nil
}

// chooseCodec выбирает первый звуковой кодек из ответа, который умеет тестер, и его номер payload type из SDP
func chooseCodec(audio *sdp.Media) (Codec, int, error) {
	var offered []string

	for _, pt := range audio.Payloads {
		info, ok := audio.Codecs[pt]
		if !ok {
			offered = append(offered, strconv.Itoa(pt))
			continue
		}

		offered = append(offered, fmt.Sprintf("%s/%d", info.Name, info.ClockRate))

		if codec, ok := MatchSDP(info.Name, info.ClockRate, info.Channels); ok && codec.IsAudio() {
			return codec, pt, nil
		}
	}

	return Codec{}, 0, fmt.Errorf("rtp: в ответе MM нет поддерживаемого кодека (есть: %s; поддерживаются: %s)",
		strings.Join(offered, ", "), SupportedList)
}

// chooseCodecFor выбирает кодек с учётом того, что тестер сам предложил в rtp_open (offered).
//
// Если MM ответил на наш offer, в его SDP только предложенные нами кодеки, и берётся первый из них (как в chooseCodec).
// Если же MM сам прислал offer (второе плечо звонка) и в нём есть кодеки, которых мы не предлагали, то отвечали мы
// только предложенными кодеками, и звук идёт на первом из них — в порядке нашего списка, а не списка MM.
// Если общих кодеков нет вовсе, берётся первый кодек MM, как в chooseCodec.
// Иначе тестер взял бы первый кодек из SDP MM (например PCMA), а в ответе у него G722: пакеты на этом
// плече шли бы с чужим payload type, и MM их отбрасывал бы.
func chooseCodecFor(audio *sdp.Media, offered []Codec) (Codec, int, error) {
	type candidate struct {
		codec Codec
		pt    int
	}

	var supported []candidate

	for _, pt := range audio.Payloads {
		info, ok := audio.Codecs[pt]
		if !ok {
			continue
		}

		if codec, ok := MatchSDP(info.Name, info.ClockRate, info.Channels); ok && codec.IsAudio() {
			supported = append(supported, candidate{codec, pt})
		}
	}

	wasOffered := func(c Codec) bool {
		for _, o := range offered {
			if o == c {
				return true
			}
		}

		return false
	}

	foreign := false

	for _, c := range supported {
		if !wasOffered(c.codec) {
			foreign = true
		}
	}

	if len(offered) == 0 || !foreign {
		return chooseCodec(audio)
	}

	for _, want := range offered {
		if !want.IsAudio() {
			continue
		}

		for _, c := range supported {
			if c.codec == want {
				return c.codec, c.pt, nil
			}
		}
	}

	// общих кодеков нет (MM ответил чем-то, чего мы не предлагали): ведём себя как раньше, берём первый кодек MM;
	// несовпадение с нашим ответом будет видно по счётчикам с другим payload type
	return chooseCodec(audio)
}

// chooseEventPT ищет telephone-event в ответе: предпочитает ту же частоту часов, что у звука; -1, если его нет
func chooseEventPT(audio *sdp.Media, codec Codec) int {
	found := -1

	for _, pt := range audio.Payloads {
		info, ok := audio.Codecs[pt]
		if !ok || !strings.EqualFold(info.Name, TelephoneEvent.Name) {
			continue
		}

		if info.ClockRate == codec.ClockRate {
			return pt
		}

		if found < 0 {
			found = pt
		}
	}

	return found
}

// SendDTMF отправляет цифры в том же потоке и возвращается, когда все они переданы.
// duration — длительность каждой цифры, gap — пауза между цифрами (в мс), volume — громкость 0..63.
func (s *Session) SendDTMF(digits string, durationMs, gapMs, volume int) error {
	events, err := ParseDTMF(digits)
	if err != nil {
		return err
	}

	if durationMs < 1 || durationMs > maxDTMFDurationMs {
		return fmt.Errorf("длительность цифры %d мс вне диапазона 1-%d", durationMs, maxDTMFDurationMs)
	}

	if gapMs < 0 || gapMs > maxDTMFDurationMs {
		return fmt.Errorf("пауза %d мс вне диапазона 0-%d", gapMs, maxDTMFDurationMs)
	}

	if volume < 0 || volume > 63 {
		return fmt.Errorf("громкость %d вне диапазона 0-63", volume)
	}

	s.mu.Lock()
	started, stopped, sending, dtmfPT, ptime := s.started, s.stopped, s.sending, s.dtmfPT, s.ptime
	s.mu.Unlock()

	switch {
	case stopped:
		return errors.New("сеанс остановлен")
	case !started:
		return errors.New("сеанс ещё не запущен: сначала rtp_start")
	case !sending:
		return errors.New("поток не отправляет RTP (send = false или направление в SDP)")
	case dtmfPT < 0:
		return errors.New("в ответе MM нет telephone-event: добавьте его в codecs при rtp_open")
	}

	packets := (durationMs + ptime - 1) / ptime

	for i, event := range events {
		job := &dtmfJob{event: event, volume: byte(volume), packets: packets, done: make(chan struct{})}

		select {
		case s.dtmfJobs <- job:
		case <-s.done:
			return errors.New("сеанс остановлен")
		}

		select {
		case <-job.done:
		case <-s.done:
			return errors.New("сеанс остановлен")
		}

		s.mu.Lock()
		s.dtmfSent.WriteByte(dtmfDigits[event])
		s.mu.Unlock()

		if gapMs > 0 && i < len(events)-1 {
			select {
			case <-time.After(time.Duration(gapMs) * time.Millisecond):
			case <-s.done:
				return errors.New("сеанс остановлен")
			}
		}
	}

	return nil
}

func (s *Session) sendLoop(loop *frameLoop) {
	defer s.wg.Done()

	if d := s.dtls; d != nil {
		// RTP не отправляем, пока DTLS-хэндшейк не дал ключи; если хэндшейк не удался, не отправляем вовсе
		select {
		case <-d.ready:
		case <-s.done:
			return
		}

		if d.err != nil {
			return
		}
	}

	clockPerFrame := uint32(s.codec.ClockPerFrame(s.ptime))
	payloadLen := len(loop.frames[0])
	packet := make([]byte, headerLen+max(payloadLen, 4))
	interval := time.Duration(s.ptime) * time.Millisecond

	// при SRTP каждый пакет (и звук, и DTMF) шифруется одним tx-контекстом; к пакету добавляется HMAC-трейлер
	var encrypted []byte

	if s.srtpTx != nil {
		encrypted = make([]byte, 0, len(packet)+srtpAuthTagLen)
	}

	header := Header{
		PayloadType: s.audioPT,
		Seq:         uint16(rand.Uint32()),
		SSRC:        rand.Uint32(),
		Marker:      true,
	}

	audioTS := rand.Uint32()
	frame := 0

	var event *dtmfState

	timer := time.NewTimer(time.Hour)
	defer timer.Stop()

	base := time.Now()

	for n := 0; ; n++ {
		if event == nil {
			select {
			case job := <-s.dtmfJobs:
				event = newDTMFState(job, audioTS, clockPerFrame)
			default:
			}
		}

		var size int

		if event != nil {
			header.PayloadType = uint8(s.dtmfPT)
			header.Timestamp = event.startTS

			marker, finished := event.fill(packet[headerLen:])
			header.Marker = marker
			size = 4

			if finished {
				close(event.job.done)
				event = nil
			}
		} else {
			header.PayloadType = s.audioPT
			header.Timestamp = audioTS
			size = copy(packet[headerLen:], loop.frames[frame])

			if frame++; frame == len(loop.frames) {
				frame = 0
			}
		}

		header.put(packet)

		out := packet[:headerLen+size]

		if s.srtpTx != nil {
			var err error

			if encrypted, err = s.srtpTx.EncryptRTP(encrypted[:0], out, nil); err != nil {
				// при исправном контексте не случается; пакет пропускаем, как неотправленный
				out = nil
			} else {
				out = encrypted
			}
		}

		if out == nil {
			// пакет не зашифрован: не отправляем
		} else if _, err := s.conn.WriteToUDP(out, s.remote); err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			// получатель может быть ещё не готов (ICMP): продолжаем, ошибки в счётчик не идут
		} else {
			s.sentPackets.Add(1)
			s.sentBytes.Add(uint64(len(out)))
		}

		header.Marker = false
		header.Seq++
		audioTS += clockPerFrame

		wait := time.Until(base.Add(time.Duration(n+1) * interval))

		if wait < -behindLimit {
			// сильно отстали (например, остановили процесс): не отправляем накопившееся пачкой
			base = time.Now()
			n = -1
			wait = interval
		}

		if wait > 0 {
			timer.Reset(wait)

			select {
			case <-s.done:
				return
			case <-timer.C:
			}
		} else {
			select {
			case <-s.done:
				return
			default:
			}
		}
	}
}

func (s *Session) receiveLoop() {
	defer s.wg.Done()

	buf := make([]byte, 2048)

	// при DTLS: SRTP-пакеты, пришедшие до окончания хэндшейка (сервер заканчивает его раньше клиента
	// и сразу шлёт медиа), ждут ключей здесь вместе со временем прихода
	type earlyPacket struct {
		data    []byte
		arrival time.Time
	}

	var early []earlyPacket

	for {
		n, from, err := s.conn.ReadFromUDP(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}

			select {
			case <-s.done:
				return
			case <-time.After(time.Millisecond):
			}

			continue
		}

		arrival := time.Now()

		if d := s.dtls; d != nil {
			// демультиплексор по RFC 7983: DTLS уходит в pion, RTP — дальше по обычному пути
			if isDTLSPacket(buf[:n]) {
				d.pc.deliver(buf[:n], from)
				continue
			}

			if !d.keysReady() {
				if len(early) < dtlsEarlyLen {
					early = append(early, earlyPacket{append([]byte(nil), buf[:n]...), arrival})
				}

				continue
			}

			if d.err != nil {
				// ключей нет: всё, что пришло, считается нерасшифрованным
				s.countSRTPFailed()
				continue
			}

			for _, p := range early {
				s.handlePacket(p.data, p.arrival)
			}

			early = nil
		}

		s.handlePacket(buf[:n], arrival)
	}
}

// runDTLS проводит DTLS-хэндшейк, выставляет SRTP-контексты сеанса и держит DTLS-соединение до остановки
// сеанса (чтобы отвечать на повторы последнего пакета хэндшейка от удалённой стороны)
func (s *Session) runDTLS(remote net.Addr) {
	defer s.wg.Done()

	d := s.dtls
	defer close(d.finished)

	began := time.Now()
	conn, err := d.handshake(remote, s.done)
	ms := round3(float64(time.Since(began).Microseconds()) / 1000)

	s.mu.Lock()
	d.err = err
	d.handshakeMs = ms

	if err == nil {
		s.srtpTx = d.tx
		s.srtpRx = d.rx
		s.stats.SRTP = SRTPSuite
		s.stats.DTLSHandshakeMs = ms
	} else {
		s.stats.DTLSError = err.Error()
	}
	s.mu.Unlock()

	close(d.ready)

	if conn == nil {
		return
	}

	<-s.done
	// close_notify уходит удалённой стороне, пока сокет сеанса ещё открыт
	conn.Close()
}

// countSRTPFailed учитывает датаграмму, которую нечем расшифровать (DTLS-хэндшейк не удался)
func (s *Session) countSRTPFailed() {
	s.mu.Lock()
	s.stats.SRTPFailedPackets++
	s.mu.Unlock()
}

// DTLSResult ждёт окончания DTLS-хэндшейка не дольше timeout и возвращает его ошибку;
// для сеанса без DTLS или ещё не запущенного — nil сразу
func (s *Session) DTLSResult(timeout time.Duration) error {
	s.mu.Lock()
	d, started := s.dtls, s.started
	s.mu.Unlock()

	if d == nil || !started {
		return nil
	}

	select {
	case <-d.ready:
		return d.err
	case <-time.After(timeout):
		return fmt.Errorf("dtls: хэндшейк не закончился за %v", timeout)
	}
}

// bestEffortFallback — свой SDP был offer RTP/AVP с a=crypto или a=fingerprint, а в ответе крипто нет:
// поток идёт без шифрования. При RTP/SAVP, UDP/TLS/RTP/SAVP и при ответе на чужой offer отката нет
func (s *Session) bestEffortFallback(audio *sdp.Media) bool {
	if s.answerer {
		return s.capPlain
	}

	if !sdp.IsAVP(s.transport) {
		return false
	}

	if s.srtpKey != "" {
		return len(audio.Crypto) == 0
	}

	if s.dtls != nil {
		return audio.Fingerprint == ""
	}

	return false
}

// SRTPFallback — SRTP был предложен в offer RTP/AVP, но ответ пришёл без крипто, и поток идёт открытым;
// или ответ RTP/AVP без a=acfg на offer RFC 5939 (основная конфигурация — открытый RTP)
func (s *Session) SRTPFallback() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.srtpFallback
}

// SRTPInfo описывает шифрование потока для лога: профиль и тег строки a=crypto удалённой стороны
// (пустой профиль — без шифрования); ignored — удалённая сторона прислала a=crypto, но у нас SRTP не включён
func (s *Session) SRTPInfo() (profile string, rxTag int, ignored bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.stats.SRTP, s.srtpRxTag, s.remoteCrypto
}

// handlePacket учитывает входящую датаграмму в статистике и записывает звук.
// При SRTP датаграмма сначала расшифровывается rx-контекстом (вызывается только из горутины приёма)
func (s *Session) handlePacket(data []byte, arrival time.Time) {
	var srtpErr error

	if s.srtpRx != nil {
		// DecryptRTP проверяет HMAC и возвращает открытый RTP без 10-байтного трейлера
		data, srtpErr = s.srtpRx.DecryptRTP(nil, data, nil)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.srtpRx != nil {
		if srtpErr != nil {
			// не расшифровался (открытый RTP, чужой ключ, испорченный пакет): отбрасываем
			s.stats.SRTPFailedPackets++
			return
		}

		s.stats.SRTPReceivedPackets++
	}

	header, payload, err := ParsePacket(data)

	if err != nil {
		s.stats.BadPackets++
		return
	}

	if s.ssrcSeen == nil {
		s.ssrcSeen = map[uint32]struct{}{}
	}

	if len(s.ssrcSeen) < maxTrackedSources {
		s.ssrcSeen[header.SSRC] = struct{}{}
	}

	isAudio := header.PayloadType == s.audioPT
	isEvent := s.dtmfPT >= 0 && int(header.PayloadType) == s.dtmfPT

	if !isAudio && !isEvent {
		s.stats.OtherPayloadPackets++

		if s.otherPT == nil {
			s.otherPT = map[uint8]uint64{}
		}

		s.otherPT[header.PayloadType]++

		return
	}

	// звук и события идут одним потоком с общей нумерацией, поэтому учитываются вместе
	if !s.trackSequence(header) {
		s.stats.Duplicates++
		return
	}

	if isEvent {
		s.stats.DTMFPackets++
		s.onEvent(header, payload)

		return
	}

	s.stats.ReceivedPackets++
	s.stats.ReceivedBytes += uint64(len(data))

	s.updateJitter(header, arrival)
	s.record(header, payload)
}

// onEvent запоминает цифру при первом пакете события; повторы и пакеты окончания того же события (тот же timestamp) не считаются
func (s *Session) onEvent(header Header, payload []byte) {
	event, _, _, ok := parseEventPayload(payload)
	if !ok {
		s.stats.BadPackets++
		return
	}

	if s.haveEvent && header.Timestamp == s.lastEventTS {
		return
	}

	s.haveEvent = true
	s.lastEventTS = header.Timestamp

	if digit, ok := dtmfDigit(event); ok {
		s.stats.DTMFReceived += string(digit)
	}
}

// trackSequence ведёт учёт номеров пакетов по RFC 3550 (приложение A.1).
// Возвращает false для дубликата.
func (s *Session) trackSequence(header Header) bool {
	src := s.src

	if src == nil || src.ssrc != header.SSRC {
		s.startSource(header)
		return true
	}

	delta := header.Seq - src.maxSeq

	switch {
	case delta == 0:
		return false
	case delta < maxDropout:
		if header.Seq < src.maxSeq {
			src.cycles += 1 << 16
		}

		src.maxSeq = header.Seq
	case delta <= math.MaxUint16-maxMisorder+1:
		// слишком большой скачок: считаем, что источник перезапустился
		s.startSource(header)
		return true
	default:
		// пакет пришёл позже следующих
		s.stats.OutOfOrder++
	}

	src.received++

	return true
}

// startSource начинает учёт нового источника; потери прежнего сохраняются
func (s *Session) startSource(header Header) {
	if s.src != nil {
		s.lostBefore += lost(s.src)
	}

	s.src = &source{ssrc: header.SSRC, base: uint32(header.Seq), maxSeq: header.Seq, received: 1}
	s.haveTransit = false
	s.recInit = false
}

func lost(src *source) uint64 {
	expected := uint64(src.cycles+uint32(src.maxSeq)) - uint64(src.base) + 1
	if expected <= src.received {
		return 0
	}

	return expected - src.received
}

// updateJitter считает межпакетную неравномерность по RFC 3550 (6.4.1)
func (s *Session) updateJitter(header Header, arrival time.Time) {
	if !s.haveTransit {
		s.firstArrival = arrival
		s.firstTS = header.Timestamp
		s.prevTransit = 0
		s.haveTransit = true

		return
	}

	rate := float64(s.codec.ClockRate)
	arrivalUnits := arrival.Sub(s.firstArrival).Seconds() * rate
	sentUnits := float64(int32(header.Timestamp - s.firstTS))
	transit := arrivalUnits - sentUnits

	diff := math.Abs(transit - s.prevTransit)
	s.prevTransit = transit
	s.jitter += (diff - s.jitter) / 16
}

// record дописывает звук пакета в WAV; на месте потерянных пакетов (и пакетов с цифрами) вставляется тишина
func (s *Session) record(header Header, payload []byte) {
	if s.recorder == nil || s.recErr != nil {
		return
	}

	s.pcm = s.decoder.Decode(payload, s.pcm)
	frameClock := uint32(len(s.pcm) / s.codec.Channels * s.codec.ClockRate / s.codec.SampleRate)

	if s.recInit {
		gap := int32(header.Timestamp - s.recNext)

		switch {
		case gap < 0:
			return // запоздавший пакет: его место уже заполнено тишиной
		case gap > 0 && int(gap) <= maxSilenceFill*s.codec.ClockRate:
			silence := make([]int16, int(gap)*s.codec.SampleRate/s.codec.ClockRate*s.codec.Channels)
			s.recErr = s.recorder.write(silence)
		}
	}

	if s.recErr == nil {
		s.recErr = s.recorder.write(s.pcm)
	}

	s.recNext = header.Timestamp + frameClock
	s.recInit = true
}

// Stats возвращает текущие счётчики; после Stop — итоговые
func (s *Session) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.stopped {
		return s.final
	}

	return s.snapshot()
}

// maxTrackedSources ограничивает память на учёт SSRC, если на порт идёт мусор со случайными идентификаторами
const maxTrackedSources = 64

// formatPayloadCounts превращает счётчики по payload type в строку "96×10, 101×1330" (по возрастанию номера)
func formatPayloadCounts(counts map[uint8]uint64) string {
	types := make([]int, 0, len(counts))
	for pt := range counts {
		types = append(types, int(pt))
	}

	sort.Ints(types)

	parts := make([]string, 0, len(types))
	for _, pt := range types {
		parts = append(parts, fmt.Sprintf("%d×%d", pt, counts[uint8(pt)]))
	}

	return strings.Join(parts, ", ")
}

func round3(x float64) float64 { return math.Round(x*1000) / 1000 }

// snapshot вызывается под s.mu
func (s *Session) snapshot() Stats {
	st := s.stats

	st.SentPackets = s.sentPackets.Load()
	st.SentBytes = s.sentBytes.Load()
	st.DTMFSent = s.dtmfSent.String()
	st.Sources = len(s.ssrcSeen)
	st.OtherPayloadTypes = formatPayloadCounts(s.otherPT)

	if s.started {
		st.DurationSec = round3(time.Since(s.startedAt).Seconds())
		st.JitterMs = round3(s.jitter / float64(s.codec.ClockRate) * 1000)
	}

	st.LostPackets = s.lostBefore
	if s.src != nil {
		st.LostPackets += lost(s.src)
	}

	if total := st.ReceivedPackets + st.DTMFPackets + st.LostPackets; total > 0 {
		st.LossPercent = round3(float64(st.LostPackets) / float64(total) * 100)
	}

	return st
}

// Running сообщает, что поток запущен и ещё не остановлен
func (s *Session) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.started && !s.stopped
}

// Stop останавливает поток, освобождает порт, закрывает запись и возвращает итоговые счётчики.
// Повторный вызов безопасен и возвращает те же значения.
func (s *Session) Stop() Stats {
	s.mu.Lock()

	if s.stopped {
		defer s.mu.Unlock()
		return s.final
	}

	s.stopped = true
	d := s.dtls
	dtlsRunning := d != nil && s.started
	s.mu.Unlock()

	close(s.done)

	if dtlsRunning {
		// сначала даём горутине DTLS закрыть соединение (close_notify идёт через ещё открытый сокет)
		<-d.finished
		d.pc.Close()
	}

	s.conn.Close()
	s.wg.Wait()

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.recorder != nil {
		if err := s.recorder.close(); err != nil && s.recErr == nil {
			s.recErr = err
		}
	}

	s.final = s.snapshot()
	if s.started {
		s.final.DurationSec = round3(time.Since(s.startedAt).Seconds())
	}

	if s.owner != nil {
		s.owner.untrack(s, s.final)
	}

	return s.final
}

// RecordError — ошибка записи WAV, если она была (проверяется после Stop)
func (s *Session) RecordError() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.recErr
}
