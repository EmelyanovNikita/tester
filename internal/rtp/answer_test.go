package rtp

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"tester_mm/internal/sdp"
)

// mmOffer собирает offer «как у MM» для плеча B: профиль m-строки transport и дополнительные строки
func mmOffer(port int, transport string, extra ...string) string {
	lines := []string{"v=0", "o=- 1 1 IN IP4 127.0.0.1", "s=-", "c=IN IP4 127.0.0.1", "t=0 0",
		"m=audio " + strconv.Itoa(port) + " " + transport + " 8 101", "a=rtpmap:8 PCMA/8000", "a=rtpmap:101 telephone-event/8000"}
	lines = append(lines, extra...)

	return strings.Join(lines, "\r\n") + "\r\n"
}

// mmCrypto — четыре строки a=crypto, как в offer MM (теги 1..4, AES_CM_128_HMAC_SHA1_80 под тегом 2)
func mmCrypto(t *testing.T) []string {
	t.Helper()

	key, err := GenSDESKey()
	if err != nil {
		t.Fatal(err)
	}

	return []string{
		"a=crypto:1 AES_256_CM_HMAC_SHA1_80 inline:" + key + key,
		"a=crypto:2 AES_CM_128_HMAC_SHA1_80 inline:" + key,
		"a=crypto:3 AES_CM_128_HMAC_SHA1_32 inline:" + key,
		"a=crypto:4 AES_256_CM_HMAC_SHA1_32 inline:" + key + key,
	}
}

const mmFingerprint = "a=fingerprint:sha-256 0A:1B:2C:3D:4E:5F:60:71:82:93:A4:B5:C6:D7:E8:F9:0A:1B:2C:3D:4E:5F:60:71:82:93:A4:B5:C6:D7:E8:F9"

// parseOwn разбирает свой SDP сеанса и возвращает аудио-секцию
func parseOwn(t *testing.T, s *Session) *sdp.Media {
	t.Helper()

	desc, err := sdp.Parse(s.Offer())
	if err != nil {
		t.Fatal(err)
	}

	audio, err := desc.Audio()
	if err != nil {
		t.Fatal(err)
	}

	return audio
}

// Профиль m-строки ответа повторяет профиль offer (RFC 3264 §6) для открытого, SDES- и DTLS-ответа
func TestAnswerTransportEcho(t *testing.T) {
	f := newTestFactory(t)
	crypto := mmCrypto(t)

	cases := []struct {
		name string
		opts OpenOptions
		want string
	}{
		{"открытый ответ на RTP/AVP", OpenOptions{AnswerTo: mmOffer(30000, "RTP/AVP")}, "RTP/AVP"},
		{"открытый ответ на RTP/AVP с a=crypto", OpenOptions{AnswerTo: mmOffer(30000, "RTP/AVP", crypto...)}, "RTP/AVP"},
		{"открытый ответ на RTP/SAVP", OpenOptions{AnswerTo: mmOffer(30000, "RTP/SAVP", crypto...)}, "RTP/SAVP"},
		{"открытый ответ на UDP/TLS/RTP/SAVP", OpenOptions{AnswerTo: mmOffer(30000, "UDP/TLS/RTP/SAVP", mmFingerprint, "a=setup:actpass")}, "UDP/TLS/RTP/SAVP"},
		{"SDES-ответ на RTP/AVP", OpenOptions{SRTP: SRTPModeSDES, AnswerTo: mmOffer(30000, "RTP/AVP", crypto...)}, "RTP/AVP"},
		{"SDES-ответ на RTP/SAVP", OpenOptions{SRTP: SRTPModeSDES, AnswerTo: mmOffer(30000, "RTP/SAVP", crypto...)}, "RTP/SAVP"},
		{"DTLS-ответ на UDP/TLS/RTP/SAVP", OpenOptions{SRTP: SRTPModeDTLS, AnswerTo: mmOffer(30000, "UDP/TLS/RTP/SAVP", mmFingerprint, "a=setup:actpass")}, "UDP/TLS/RTP/SAVP"},
		{"явный transport сильнее offer", OpenOptions{SRTP: SRTPModeSDES, Transport: "RTP/AVP", AnswerTo: mmOffer(30000, "RTP/SAVP", crypto...)}, "RTP/AVP"},
		{"свой offer по умолчанию", OpenOptions{SRTP: SRTPModeSDES}, "RTP/AVP"},
		{"свой offer RTP/SAVP", OpenOptions{SRTP: SRTPModeSDES, Transport: sdp.TransportSAVP}, "RTP/SAVP"},
		{"свой offer UDP/TLS/RTP/SAVP", OpenOptions{SRTP: SRTPModeDTLS, Transport: sdp.TransportTLSSAVP}, "UDP/TLS/RTP/SAVP"},
	}

	for _, c := range cases {
		s := openSession(t, f, c.opts)

		if audio := parseOwn(t, s); audio.Proto != c.want || s.Transport() != c.want {
			t.Errorf("%s: m-строка %q (Transport %q), ожидалось %q:\n%s", c.name, audio.Proto, s.Transport(), c.want, s.Offer())
		}

		// открытый ответ не несёт крипто-атрибутов, даже если они были в offer
		if c.opts.SRTP == "" && c.opts.AnswerTo != "" {
			if text := s.Offer(); strings.Contains(text, "a=crypto") || strings.Contains(text, "a=fingerprint") || strings.Contains(text, "a=setup") {
				t.Errorf("%s: в открытом ответе крипто-атрибуты:\n%s", c.name, text)
			}
		}
	}

	if _, err := f.Open(OpenOptions{Transport: "RTP/XYZ"}); err == nil || !strings.Contains(err.Error(), "transport") {
		t.Errorf("неизвестный transport: %v", err)
	}

	if _, err := f.Open(OpenOptions{Transport: sdp.TransportSAVP, Offer: "v=0\r\nm=audio 24500 RTP/AVP 0\r\n"}); err == nil {
		t.Error("transport с готовым SDP принят")
	}
}

// SDES-ответ на offer MM с четырьмя a=crypto: одна строка, тег строки AES_CM_128_HMAC_SHA1_80 (2), свой ключ
func TestSDESAnswerToMMOffer(t *testing.T) {
	f := newTestFactory(t)

	s := openSession(t, f, OpenOptions{SRTP: SRTPModeSDES, AnswerTo: mmOffer(30000, "RTP/SAVP", mmCrypto(t)...)})

	audio := parseOwn(t, s)
	if len(audio.Crypto) != 1 || audio.Crypto[0].Tag != 2 || audio.Crypto[0].Suite != SRTPSuite || audio.Crypto[0].KeyB64 != s.srtpKey {
		t.Errorf("a=crypto в ответе: %+v", audio.Crypto)
	}
}

// DTLS-ответ на offer MM (UDP/TLS/RTP/SAVP, a=setup:actpass): свой fingerprint, a=setup:active по умолчанию
// (RFC 5763 §5) или заданный, без a=crypto
func TestDTLSAnswer(t *testing.T) {
	f := newTestFactory(t)
	offer := mmOffer(30000, "UDP/TLS/RTP/SAVP", mmFingerprint, "a=setup:actpass")

	_, fp, err := DTLSCertificate()
	if err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		setup string
		want  string
	}{{"", SetupActive}, {SetupActive, SetupActive}, {SetupPassive, SetupPassive}, {SetupActPass, SetupActPass}} {
		s := openSession(t, f, OpenOptions{SRTP: SRTPModeDTLS, DTLSSetup: c.setup, AnswerTo: offer})
		audio := parseOwn(t, s)

		if audio.Setup != c.want || audio.Fingerprint != fp || audio.FingerprintAlgo != FingerprintAlgo || len(audio.Crypto) != 0 {
			t.Errorf("dtls_setup %q: setup %q (ожидалось %q), fp %q, crypto %v:\n%s", c.setup, audio.Setup, c.want, audio.Fingerprint, audio.Crypto, s.Offer())
		}

		if audio.Proto != sdp.TransportTLSSAVP {
			t.Errorf("dtls_setup %q: m-строка %q", c.setup, audio.Proto)
		}
	}

	if _, err := f.Open(OpenOptions{SRTP: SRTPModeDTLS, AnswerTo: mmOffer(30000, "RTP/AVP")}); err == nil || !strings.Contains(err.Error(), "в offer нет a=fingerprint") {
		t.Errorf("DTLS-ответ на offer без a=fingerprint: %v", err)
	}
}

// Порча ответа для негативных проверок MM
func TestAnswerMangles(t *testing.T) {
	f := newTestFactory(t)
	sdesOffer := mmOffer(30000, "RTP/SAVP", mmCrypto(t)...)
	dtlsOffer := mmOffer(30000, "UDP/TLS/RTP/SAVP", mmFingerprint, "a=setup:actpass")

	// тег, которого не было в offer: наибольший тег offer + 1
	s := openSession(t, f, OpenOptions{SRTP: SRTPModeSDES, AnswerTo: sdesOffer, AnswerMangle: MangleCryptoWrongTag})
	if audio := parseOwn(t, s); len(audio.Crypto) != 1 || audio.Crypto[0].Tag != 5 || audio.Crypto[0].Suite != SRTPSuite {
		t.Errorf("%s: %+v", MangleCryptoWrongTag, audio.Crypto)
	}

	// две строки a=crypto, обе с тегами из offer и разными ключами
	s = openSession(t, f, OpenOptions{SRTP: SRTPModeSDES, AnswerTo: sdesOffer, AnswerMangle: MangleCryptoTwo})
	audio := parseOwn(t, s)

	if len(audio.Crypto) != 2 || audio.Crypto[0].Tag != 2 || audio.Crypto[1].Tag != 1 || audio.Crypto[0].KeyB64 == audio.Crypto[1].KeyB64 {
		t.Errorf("%s: %+v", MangleCryptoTwo, audio.Crypto)
	}

	// в offer одна строка: вторая строка ответа — со следующим тегом
	single := mmOffer(30000, "RTP/SAVP", "a=crypto:7 AES_CM_128_HMAC_SHA1_80 inline:"+s.srtpKey)
	s = openSession(t, f, OpenOptions{SRTP: SRTPModeSDES, AnswerTo: single, AnswerMangle: MangleCryptoTwo})

	if audio := parseOwn(t, s); len(audio.Crypto) != 2 || audio.Crypto[0].Tag != 7 || audio.Crypto[1].Tag != 8 {
		t.Errorf("%s при одной строке в offer: %+v", MangleCryptoTwo, audio.Crypto)
	}

	// DTLS без a=fingerprint: a=setup остаётся
	s = openSession(t, f, OpenOptions{SRTP: SRTPModeDTLS, AnswerTo: dtlsOffer, AnswerMangle: MangleNoFingerprint})
	if audio := parseOwn(t, s); audio.Fingerprint != "" || audio.Setup != SetupActive {
		t.Errorf("%s: fp %q setup %q:\n%s", MangleNoFingerprint, audio.Fingerprint, audio.Setup, s.Offer())
	}

	// DTLS без a=setup: a=fingerprint остаётся
	s = openSession(t, f, OpenOptions{SRTP: SRTPModeDTLS, AnswerTo: dtlsOffer, AnswerMangle: MangleNoSetup})
	if audio := parseOwn(t, s); audio.Fingerprint == "" || audio.Setup != "" {
		t.Errorf("%s: fp %q setup %q:\n%s", MangleNoSetup, audio.Fingerprint, audio.Setup, s.Offer())
	}

	errCases := []struct {
		name string
		opts OpenOptions
		want string
	}{
		{"без offer", OpenOptions{SRTP: SRTPModeSDES, AnswerMangle: MangleCryptoTwo}, "только вместе с offer"},
		{"crypto_* без sdes", OpenOptions{SRTP: SRTPModeDTLS, AnswerTo: dtlsOffer, AnswerMangle: MangleCryptoWrongTag}, "srtp = \"sdes\""},
		{"no_* без dtls", OpenOptions{SRTP: SRTPModeSDES, AnswerTo: sdesOffer, AnswerMangle: MangleNoSetup}, "srtp = \"dtls\""},
		{"открытый ответ", OpenOptions{AnswerTo: sdesOffer, AnswerMangle: MangleCryptoTwo}, "srtp = \"sdes\""},
		{"неизвестная порча", OpenOptions{SRTP: SRTPModeSDES, AnswerTo: sdesOffer, AnswerMangle: "zzz"}, "answer_mangle: \"zzz\""},
	}

	for _, c := range errCases {
		session, err := f.Open(c.opts)
		if err == nil {
			session.Stop()
			t.Errorf("%s: ошибки нет", c.name)

			continue
		}

		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: ожидалась ошибка с %q, получили: %v", c.name, c.want, err)
		}
	}
}

// PlainOffer: тот же порт и кодеки, RTP/AVP, без крипто, версия o= 1 — для re-INVITE без шифрования
func TestPlainOffer(t *testing.T) {
	f := newTestFactory(t)

	for _, opts := range []OpenOptions{
		{Codecs: []Codec{PCMA}, SRTP: SRTPModeSDES, Transport: sdp.TransportSAVP},
		{Codecs: []Codec{PCMA}, SRTP: SRTPModeDTLS},
		{Codecs: []Codec{PCMA}},
	} {
		s := openSession(t, f, opts)

		text := s.PlainOffer()
		if strings.Contains(text, "a=crypto") || strings.Contains(text, "a=fingerprint") || strings.Contains(text, "a=setup") {
			t.Errorf("%+v: крипто в sdp_plain:\n%s", opts, text)
		}

		if !strings.Contains(text, "o=tester 0 1 ") {
			t.Errorf("%+v: версия o= не 1:\n%s", opts, text)
		}

		desc, _ := sdp.Parse(text)
		audio, _ := desc.Audio()

		if audio.Port != s.Port() || audio.Proto != sdp.TransportAVP || audio.Codecs[8].Name != "PCMA" {
			t.Errorf("%+v: sdp_plain порт %d (ожидался %d), профиль %q:\n%s", opts, audio.Port, s.Port(), audio.Proto, text)
		}
	}

	ready := "v=0\r\nc=IN IP4 127.0.0.1\r\nm=audio 24500 RTP/AVP 0\r\n"
	if s := openSession(t, f, OpenOptions{Offer: ready, Port: 24500}); s.PlainOffer() != ready {
		t.Errorf("готовый SDP: sdp_plain %q", s.PlainOffer())
	}
}

// Свой offer RTP/AVP с a=crypto (best-effort SRTP), ответ без a=crypto (так отвечает MM при srtp disabled):
// поток идёт открытым в обе стороны; при RTP/SAVP отката нет (ошибка, проверяется в TestOpenSRTPOffer)
func TestBestEffortFallback(t *testing.T) {
	for _, mode := range []string{SRTPModeSDES, SRTPModeDTLS} {
		t.Run(mode, func(t *testing.T) {
			f := newTestFactory(t)

			a := openSession(t, f, OpenOptions{Codecs: []Codec{PCMA}, SRTP: mode})
			b := openSession(t, f, OpenOptions{Codecs: []Codec{PCMA}, AnswerTo: a.Offer()})

			if err := a.Start(StartOptions{RemoteSDP: b.Offer(), ToneHz: 440}); err != nil {
				t.Fatal(err)
			}

			if err := b.Start(StartOptions{RemoteSDP: a.Offer(), ToneHz: 1000}); err != nil {
				t.Fatal(err)
			}

			if !a.SRTPFallback() || b.SRTPFallback() {
				t.Errorf("SRTPFallback: a %v, b %v", a.SRTPFallback(), b.SRTPFallback())
			}

			time.Sleep(300 * time.Millisecond)

			sa, sb := a.Stop(), b.Stop()

			for _, x := range []struct {
				name string
				st   Stats
			}{{"a", sa}, {"b", sb}} {
				if x.st.SRTP != "" || x.st.SRTPKeying != "" || x.st.ReceivedPackets < 10 || x.st.BadPackets != 0 {
					t.Errorf("%s: srtp %q keying %q принято %d мусор %d", x.name, x.st.SRTP, x.st.SRTPKeying, x.st.ReceivedPackets, x.st.BadPackets)
				}
			}
		})
	}
}

// DTLS-ответ тестера на DTLS-offer другого сеанса (как плечо B на offer MM): роли active и passive,
// хэндшейк проходит, SRTP идёт в обе стороны, профиль UDP/TLS/RTP/SAVP
func TestDTLSAnswerLoopback(t *testing.T) {
	for _, c := range []struct {
		setup        string
		offerRole    string
		answererRole string
	}{
		{SetupActive, DTLSRoleServer, DTLSRoleClient},
		{SetupPassive, DTLSRoleClient, DTLSRoleServer},
	} {
		t.Run(c.setup, func(t *testing.T) {
			f := newTestFactory(t)

			a := openSession(t, f, OpenOptions{Codecs: []Codec{PCMA}, SRTP: SRTPModeDTLS, Transport: sdp.TransportTLSSAVP})
			b := openSession(t, f, OpenOptions{Codecs: []Codec{PCMA}, SRTP: SRTPModeDTLS, DTLSSetup: c.setup, AnswerTo: a.Offer()})

			if audio := parseOwn(t, b); audio.Proto != sdp.TransportTLSSAVP || audio.Setup != c.setup {
				t.Fatalf("ответ: %q, a=setup:%s", audio.Proto, audio.Setup)
			}

			if err := a.Start(StartOptions{RemoteSDP: b.Offer(), ToneHz: 440}); err != nil {
				t.Fatal(err)
			}

			if err := b.Start(StartOptions{RemoteSDP: a.Offer(), ToneHz: 1000}); err != nil {
				t.Fatal(err)
			}

			for _, s := range []*Session{a, b} {
				if err := s.DTLSResult(3 * time.Second); err != nil {
					t.Fatal(err)
				}
			}

			time.Sleep(300 * time.Millisecond)

			sa, sb := a.Stop(), b.Stop()

			for _, x := range []struct {
				name string
				st   Stats
				role string
			}{{"offerer", sa, c.offerRole}, {"answerer", sb, c.answererRole}} {
				st := x.st
				if st.SRTP != SRTPSuite || st.DTLSRole != x.role || st.SRTPReceivedPackets < 10 || st.SRTPFailedPackets != 0 {
					t.Errorf("%s: srtp %q роль %q (ожидалась %s) расшифровано %d не расшифровано %d", x.name, st.SRTP, st.DTLSRole, x.role, st.SRTPReceivedPackets, st.SRTPFailedPackets)
				}
			}
		})
	}
}
