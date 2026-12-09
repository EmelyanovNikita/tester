package rtp

import (
	"net"
	"regexp"
	"strings"
	"testing"
	"time"

	"tester_mm/internal/sdp"
)

func TestFingerprintFormat(t *testing.T) {
	// известные хэши строки "abc"
	if got, want := Fingerprint([]byte("abc"), "sha-256"),
		"BA:78:16:BF:8F:01:CF:EA:41:41:40:DE:5D:AE:22:23:B0:03:61:A3:96:17:7A:9C:B4:10:FF:61:F2:00:15:AD"; got != want {
		t.Errorf("sha-256: %s", got)
	}

	if got, want := Fingerprint([]byte("abc"), "SHA-1"), "A9:99:3E:36:47:06:81:6A:BA:3E:25:71:78:50:C2:6C:9C:D0:D8:9D"; got != want {
		t.Errorf("sha-1: %s", got)
	}

	if got := Fingerprint([]byte("abc"), "md5"); got != "" {
		t.Errorf("md5: %q, ожидалась пустая строка", got)
	}

	cert, fp, err := DTLSCertificate()
	if err != nil {
		t.Fatal(err)
	}

	// 32 байта hex верхним регистром через ':'
	if !regexp.MustCompile(`^([0-9A-F]{2}:){31}[0-9A-F]{2}$`).MatchString(fp) {
		t.Errorf("формат fingerprint: %q", fp)
	}

	if fp != Fingerprint(cert.Certificate[0], "sha-256") {
		t.Error("fingerprint не от DER сертификата")
	}

	// сертификат один на процесс
	if _, fp2, _ := DTLSCertificate(); fp2 != fp {
		t.Error("сертификат пересоздан")
	}
}

func TestDTLSIsClient(t *testing.T) {
	cases := []struct {
		local, remote string
		client        bool
	}{
		{SetupActPass, "passive", true},
		{SetupActPass, "PASSIVE", true},
		{SetupActPass, "active", false},
		{SetupActPass, "", false},
		{SetupActPass, "actpass", true},
		{SetupActive, "passive", true},
		{SetupPassive, "active", false},
		{SetupPassive, "actpass", false},
	}

	for _, c := range cases {
		if got := dtlsIsClient(c.local, c.remote); got != c.client {
			t.Errorf("свой %s, удалённый %q: клиент = %v", c.local, c.remote, got)
		}
	}
}

func TestIsDTLSPacket(t *testing.T) {
	for b, want := range map[byte]bool{0: false, 19: false, 20: true, 22: true, 23: true, 63: true, 64: false, 128: false, 191: false} {
		if got := isDTLSPacket([]byte{b, 0}); got != want {
			t.Errorf("первый байт %d: %v", b, got)
		}
	}

	if isDTLSPacket(nil) {
		t.Error("пустая датаграмма")
	}
}

func TestOpenDTLSOffer(t *testing.T) {
	f := newTestFactory(t)

	s := openSession(t, f, OpenOptions{Codecs: []Codec{PCMA}, SRTP: SRTPModeDTLS})

	desc, err := sdp.Parse(s.Offer())
	if err != nil {
		t.Fatal(err)
	}

	audio, _ := desc.Audio()
	_, fp, _ := DTLSCertificate()

	if audio.FingerprintAlgo != "sha-256" || audio.Fingerprint != fp || audio.Setup != SetupActPass {
		t.Errorf("offer: algo %q fp %q setup %q", audio.FingerprintAlgo, audio.Fingerprint, audio.Setup)
	}

	if len(audio.Crypto) != 0 || strings.Contains(s.Offer(), "a=crypto") || audio.Proto != "RTP/AVP" {
		t.Errorf("в DTLS-offer a=crypto или не RTP/AVP:\n%s", s.Offer())
	}

	p := openSession(t, f, OpenOptions{Codecs: []Codec{PCMA}, SRTP: SRTPModeDTLS, DTLSSetup: SetupPassive})
	if !strings.Contains(p.Offer(), "a=setup:passive\r\n") {
		t.Errorf("dtls_setup не попал в offer:\n%s", p.Offer())
	}

	if _, err := f.Open(OpenOptions{SRTP: SRTPModeDTLS, DTLSSetup: "holdconn"}); err == nil {
		t.Error("неверный dtls_setup принят")
	}

	if _, err := f.Open(OpenOptions{DTLSSetup: SetupPassive}); err == nil {
		t.Error("dtls_setup без srtp = dtls принят")
	}

	// без a=fingerprint у удалённой стороны rtp_start падает, если свой offer UDP/TLS/RTP/SAVP
	// (при RTP/AVP — откат на открытый RTP, см. TestBestEffortFallback)
	tls := openSession(t, f, OpenOptions{Codecs: []Codec{PCMA}, SRTP: SRTPModeDTLS, Transport: sdp.TransportTLSSAVP})

	err = tls.Start(StartOptions{RemoteSDP: answerSDP(40000, "8", "a=rtpmap:8 PCMA/8000"), ToneHz: -1})
	if err == nil || !strings.Contains(err.Error(), "нет a=fingerprint") {
		t.Errorf("ожидалась ошибка про a=fingerprint, получили %v", err)
	}
}

// dtlsPair открывает два DTLS-сеанса: a предлагает actpass, b — заданную роль, и запускает их друг на друга.
// tamper меняет SDP b, который получает a (для негативных проверок)
func dtlsPair(t *testing.T, bSetup string, tamper func(string) string) (*Session, *Session) {
	t.Helper()

	f := newTestFactory(t)

	a := openSession(t, f, OpenOptions{Codecs: []Codec{PCMA, TelephoneEvent}, DTMFPT: 96, SRTP: SRTPModeDTLS})
	b := openSession(t, f, OpenOptions{Codecs: []Codec{PCMA, TelephoneEvent}, DTMFPT: 96, SRTP: SRTPModeDTLS, DTLSSetup: bSetup})

	bOffer := b.Offer()
	if tamper != nil {
		bOffer = tamper(bOffer)
	}

	if err := a.Start(StartOptions{RemoteSDP: bOffer, ToneHz: 440}); err != nil {
		t.Fatal(err)
	}

	if err := b.Start(StartOptions{RemoteSDP: a.Offer(), ToneHz: 1000}); err != nil {
		t.Fatal(err)
	}

	return a, b
}

func TestDTLSLoopback(t *testing.T) {
	for _, c := range []struct {
		bSetup  string
		aRole   string
		bRole   string
		comment string
	}{
		{SetupPassive, DTLSRoleClient, DTLSRoleServer, "a actpass, b passive: a — клиент (как тестер с MSR)"},
		{SetupActive, DTLSRoleServer, DTLSRoleClient, "a actpass, b active: a — сервер"},
	} {
		t.Run(c.bSetup, func(t *testing.T) {
			a, b := dtlsPair(t, c.bSetup, nil)

			for _, s := range []*Session{a, b} {
				if err := s.DTLSResult(3 * time.Second); err != nil {
					t.Fatalf("%s: %v", c.comment, err)
				}
			}

			time.Sleep(300 * time.Millisecond)

			if err := b.SendDTMF("1R", 60, 20, 10); err != nil {
				t.Fatal(err)
			}

			time.Sleep(100 * time.Millisecond)

			sa, sb := a.Stop(), b.Stop()

			for _, x := range []struct {
				name string
				st   Stats
				role string
			}{{"a", sa, c.aRole}, {"b", sb, c.bRole}} {
				st := x.st
				if st.SRTPKeying != SRTPModeDTLS || st.SRTP != SRTPSuite || st.DTLSRole != x.role || st.DTLSError != "" {
					t.Errorf("%s: keying %q srtp %q role %q (ожидалась %s) err %q", x.name, st.SRTPKeying, st.SRTP, st.DTLSRole, x.role, st.DTLSError)
				}

				if st.SRTPReceivedPackets < 10 || st.SRTPFailedPackets != 0 || st.BadPackets != 0 {
					t.Errorf("%s: расшифровано %d, не расшифровано %d, мусор %d", x.name, st.SRTPReceivedPackets, st.SRTPFailedPackets, st.BadPackets)
				}

				if st.DTLSHandshakeMs <= 0 {
					t.Errorf("%s: dtls_handshake_ms = %v", x.name, st.DTLSHandshakeMs)
				}
			}

			if sa.LostPackets != 0 {
				t.Errorf("a: потеряно %d", sa.LostPackets)
			}

			// DTMF шифруется тем же контекстом и доходит
			if sa.DTMFReceived != "1R" {
				t.Errorf("a: dtmf_received = %q", sa.DTMFReceived)
			}
		})
	}
}

// Подменённый a=fingerprint: сертификат пира не совпадает, хэндшейк падает, медиа не идёт
func TestDTLSFingerprintMismatch(t *testing.T) {
	const fake = "00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF"

	_, fp, _ := DTLSCertificate()

	a, b := dtlsPair(t, SetupPassive, func(offer string) string { return strings.Replace(offer, fp, fake, 1) })

	err := a.DTLSResult(DTLSHandshakeTimeout + time.Second)
	if err == nil || !strings.Contains(err.Error(), "не совпадает") {
		t.Fatalf("ожидалась ошибка сверки fingerprint, получили %v", err)
	}

	// b получает alert от a и тоже не устанавливает SRTP
	_ = b.DTLSResult(DTLSHandshakeTimeout + time.Second)

	time.Sleep(100 * time.Millisecond)

	sa, sb := a.Stop(), b.Stop()

	if sa.SRTP != "" || sa.DTLSError == "" || sa.SentPackets != 0 {
		t.Errorf("a: srtp %q, dtls_error %q, отправлено %d", sa.SRTP, sa.DTLSError, sa.SentPackets)
	}

	if sb.SRTP != "" || sb.SentPackets != 0 {
		t.Errorf("b: srtp %q, отправлено %d", sb.SRTP, sb.SentPackets)
	}
}

// Демультиплексор: DTLS-датаграмма, пришедшая после хэндшейка, уходит в pion, а не в RTP-обработку,
// открытый RTP на тот же сокет считается нерасшифрованным, а SRTP от пира идёт как обычно
func TestDTLSDemux(t *testing.T) {
	a, b := dtlsPair(t, SetupPassive, nil)

	for _, s := range []*Session{a, b} {
		if err := s.DTLSResult(3 * time.Second); err != nil {
			t.Fatal(err)
		}
	}

	stray := listener(t)
	target := &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: a.Port()}

	// запись приложения DTLS (тип 23) с мусором: pion её отбросит, в счётчики RTP она не попадает
	strayDTLS := append([]byte{23, 0xfe, 0xfd, 0, 1, 0, 0, 0, 0, 0, 9, 0, 4}, 1, 2, 3, 4)

	for i := 0; i < 3; i++ {
		if _, err := stray.WriteToUDP(strayDTLS, target); err != nil {
			t.Fatal(err)
		}
	}

	// открытый RTP
	plain := packetAt(0x1234, 1, 160, 8, make([]byte, 160))
	if _, err := stray.WriteToUDP(plain, target); err != nil {
		t.Fatal(err)
	}

	time.Sleep(300 * time.Millisecond)

	sa := a.Stop()
	b.Stop()

	if sa.SRTPFailedPackets != 1 || sa.BadPackets != 0 {
		t.Errorf("не расшифровано %d (ожидался 1 открытый RTP), мусор %d", sa.SRTPFailedPackets, sa.BadPackets)
	}

	if sa.SRTPReceivedPackets < 10 || sa.Sources != 1 {
		t.Errorf("расшифровано %d, источников %d", sa.SRTPReceivedPackets, sa.Sources)
	}
}
