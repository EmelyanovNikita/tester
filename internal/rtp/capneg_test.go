package rtp

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"tester_mm/internal/sdp"
)

// offer5939 переделывает SDP offerer'а (RTP/SAVP + a=crypto:1 или UDP/TLS/RTP/SAVP + a=fingerprint + a=setup) в offer
// «как у MM при optional» (RFC 5939): m-строка RTP/AVP, крипто только в a=acap, a=tcap и a=pcfg.
// SDES: четыре a=acap, настоящий ключ — под acap 3 (crypto:3 AES_CM_128_HMAC_SHA1_80), как в ТЗ MM §3.2
func offer5939(t *testing.T, offer string) string {
	t.Helper()

	var (
		out    []string
		crypto string
		fp     string
		setup  string
	)

	for _, line := range strings.Split(strings.TrimRight(offer, "\r\n"), "\r\n") {
		switch {
		case strings.HasPrefix(line, "m=audio "):
			fields := strings.Fields(line)
			fields[2] = sdp.TransportAVP
			out = append(out, strings.Join(fields, " "))
		case strings.HasPrefix(line, "a=crypto:"):
			_, rest, _ := strings.Cut(line, " ")
			crypto = rest
		case strings.HasPrefix(line, "a=fingerprint:"):
			fp = strings.TrimPrefix(line, "a=")
		case strings.HasPrefix(line, "a=setup:"):
			setup = strings.TrimPrefix(line, "a=")
		default:
			out = append(out, line)
		}
	}

	key, err := GenSDESKey()
	if err != nil {
		t.Fatal(err)
	}

	switch {
	case crypto != "":
		out = append(out, "a=tcap:1 RTP/SAVP",
			"a=acap:1 crypto:1 AES_256_CM_HMAC_SHA1_80 inline:"+key+key,
			"a=acap:2 crypto:2 AES_256_CM_HMAC_SHA1_32 inline:"+key+key,
			"a=acap:3 crypto:3 "+crypto,
			"a=acap:4 crypto:4 AES_CM_128_HMAC_SHA1_32 inline:"+key,
			"a=pcfg:1 t=1 a=1|2|3|4")
	case fp != "":
		out = append(out, "a=tcap:1 UDP/TLS/RTP/SAVP", "a=acap:1 "+setup, "a=acap:2 "+fp, "a=pcfg:1 t=1 a=1,2")
	default:
		t.Fatal("в offer нет крипто")
	}

	return strings.Join(out, "\r\n") + "\r\n"
}

// Разбор RFC 5939 в sdp и выбор потенциальной конфигурации: SDES — acap 3, DTLS — acap 1,2
func TestCapConfigParse(t *testing.T) {
	text := mmOffer(30000, "RTP/AVP", "a=tcap:1 RTP/SAVP RTP/SAVPF",
		"a=acap:1 crypto:1 AES_256_CM_HMAC_SHA1_80 inline:QUJD", "a=acap:3 crypto:3 AES_CM_128_HMAC_SHA1_80 inline:REVG",
		"a=pcfg:1 t=1 a=1|3", "a=pcfg:2 t=2 a=[1],3", "a=acfg:1 t=1 a=3")

	desc, err := sdp.Parse(text)
	if err != nil {
		t.Fatal(err)
	}

	audio, _ := desc.Audio()
	if audio.TCap[1] != "RTP/SAVP" || audio.TCap[2] != "RTP/SAVPF" || len(audio.ACap) != 2 || len(audio.Crypto) != 0 {
		t.Fatalf("tcap %v acap %v crypto %v", audio.TCap, audio.ACap, audio.Crypto)
	}

	if len(audio.PCfg) != 2 || audio.PCfg[0].Num != 1 || len(audio.PCfg[0].A) != 2 || audio.PCfg[0].A[1][0] != 3 ||
		len(audio.PCfg[1].A) != 1 || len(audio.PCfg[1].A[0]) != 2 || len(audio.ACfg) != 1 {
		t.Fatalf("pcfg %+v acfg %v", audio.PCfg, audio.ACfg)
	}

	choice, derived, err := chooseCapConfig(audio, SRTPModeSDES)
	if err != nil {
		t.Fatal(err)
	}

	if choice.acfg() != "1 t=1 a=3" || derived.Proto != "RTP/SAVP" || len(derived.Crypto) != 1 || derived.Crypto[0].Tag != 3 {
		t.Fatalf("выбор %q, секция %q %v", choice.acfg(), derived.Proto, derived.Crypto)
	}

	if _, _, err := chooseCapConfig(audio, SRTPModeDTLS); err == nil {
		t.Error("DTLS-конфигурации в offer нет, ожидалась ошибка")
	}
}

// Ответ на offer RFC 5939: SDES и DTLS по a=acfg, открытый ответ, все порчи a=acfg, fingerprint_wrong
func TestCapAnswer(t *testing.T) {
	f := newTestFactory(t)

	sdesOffer := offer5939(t, openSession(t, f, OpenOptions{SRTP: SRTPModeSDES, Transport: sdp.TransportSAVP}).Offer())
	dtlsOffer := offer5939(t, openSession(t, f, OpenOptions{SRTP: SRTPModeDTLS, Transport: sdp.TransportTLSSAVP}).Offer())

	cases := []struct {
		name      string
		opts      OpenOptions
		proto     string
		acfg      []string
		crypto    int
		cryptoTag int
		fp        bool
		setup     string
		capPlain  bool
	}{
		{"SDES", OpenOptions{SRTP: SRTPModeSDES, AnswerTo: sdesOffer}, "RTP/SAVP", []string{"1 t=1 a=3"}, 1, 3, false, "", false},
		{"DTLS", OpenOptions{SRTP: SRTPModeDTLS, AnswerTo: dtlsOffer}, "UDP/TLS/RTP/SAVP", []string{"1 t=1 a=1,2"}, 0, 0, true, "active", false},
		{"DTLS passive", OpenOptions{SRTP: SRTPModeDTLS, DTLSSetup: SetupPassive, AnswerTo: dtlsOffer}, "UDP/TLS/RTP/SAVP", []string{"1 t=1 a=1,2"}, 0, 0, true, "passive", false},
		{"открытый на SDES", OpenOptions{AnswerTo: sdesOffer}, "RTP/AVP", nil, 0, 0, false, "", false},
		{"открытый на DTLS", OpenOptions{AnswerTo: dtlsOffer}, "RTP/AVP", nil, 0, 0, false, "", false},
		{"AVP + a=crypto без acfg", OpenOptions{SRTP: SRTPModeSDES, AnswerTo: sdesOffer, Transport: "RTP/AVP", AnswerMangle: MangleACfgMissing}, "RTP/AVP", nil, 1, 3, false, "", true},
		{"AVP + fingerprint без acfg", OpenOptions{SRTP: SRTPModeDTLS, AnswerTo: dtlsOffer, Transport: "RTP/AVP", AnswerMangle: MangleACfgMissing}, "RTP/AVP", nil, 0, 0, true, "active", true},
		{"SAVP без acfg", OpenOptions{SRTP: SRTPModeSDES, AnswerTo: sdesOffer, AnswerMangle: MangleACfgMissing}, "RTP/SAVP", nil, 1, 3, false, "", false},
		{"AVP с валидным acfg", OpenOptions{SRTP: SRTPModeSDES, AnswerTo: sdesOffer, Transport: "RTP/AVP"}, "RTP/AVP", []string{"1 t=1 a=3"}, 1, 3, false, "", false},
		{"чужой номер pcfg", OpenOptions{SRTP: SRTPModeSDES, AnswerTo: sdesOffer, AnswerMangle: MangleACfgWrongCfg}, "RTP/SAVP", []string{"2 t=1 a=3"}, 1, 3, false, "", false},
		{"чужой номер acap", OpenOptions{SRTP: SRTPModeSDES, AnswerTo: sdesOffer, AnswerMangle: MangleACfgWrongACap}, "RTP/SAVP", []string{"1 t=1 a=5"}, 1, 3, false, "", false},
		{"чужой номер acap DTLS", OpenOptions{SRTP: SRTPModeDTLS, AnswerTo: dtlsOffer, AnswerMangle: MangleACfgWrongACap}, "UDP/TLS/RTP/SAVP", []string{"1 t=1 a=1,3"}, 0, 0, true, "active", false},
		{"два acfg", OpenOptions{SRTP: SRTPModeSDES, AnswerTo: sdesOffer, AnswerMangle: MangleACfgTwo}, "RTP/SAVP", []string{"1 t=1 a=3", "1 t=1 a=3"}, 1, 3, false, "", false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := openSession(t, f, c.opts)
			audio := parseOwn(t, s)

			if audio.Proto != c.proto || strings.Join(audio.ACfg, ";") != strings.Join(c.acfg, ";") ||
				len(audio.Crypto) != c.crypto || (audio.Fingerprint != "") != c.fp || audio.Setup != c.setup ||
				s.capPlain != c.capPlain {
				t.Fatalf("ответ:\n%s\ncapPlain %v", s.Offer(), s.capPlain)
			}

			if c.cryptoTag != 0 && (audio.Crypto[0].Tag != c.cryptoTag || audio.Crypto[0].Suite != SRTPSuite) {
				t.Errorf("a=crypto %+v", audio.Crypto[0])
			}
		})
	}

	// fingerprint_wrong: в ответе fingerprint, не совпадающий со своим сертификатом
	s := openSession(t, f, OpenOptions{SRTP: SRTPModeDTLS, AnswerTo: dtlsOffer, AnswerMangle: MangleFingerprintWrong})
	_, own, err := DTLSCertificate()
	if err != nil {
		t.Fatal(err)
	}

	if fp := parseOwn(t, s).Fingerprint; fp == "" || fp == own || len(fp) != len(own) {
		t.Errorf("fingerprint_wrong: %q (свой %q)", fp, own)
	}

	// ошибки сочетаний
	for _, opts := range []OpenOptions{
		{AnswerTo: sdesOffer, AnswerMangle: MangleACfgMissing},
		{SRTP: SRTPModeSDES, AnswerTo: mmOffer(30000, "RTP/SAVP", mmCrypto(t)...), AnswerMangle: MangleACfgTwo},
		{SRTP: SRTPModeSDES, AnswerTo: dtlsOffer},
		{SRTP: SRTPModeSDES, AnswerTo: sdesOffer, AnswerMangle: MangleFingerprintWrong},
	} {
		if _, err := f.Open(opts); err == nil {
			t.Errorf("ожидалась ошибка: %+v", opts)
		}
	}
}

// Ответ на offer RFC 5939 вживую на loopback: SDES и DTLS по a=acfg — SRTP в обе стороны;
// ответ RTP/AVP + a=crypto без a=acfg — открытый RTP у answerer'а
func TestCapAnswerLoopback(t *testing.T) {
	cases := []struct {
		name   string
		mode   string
		answer OpenOptions
		srtp   string
	}{
		{"sdes", SRTPModeSDES, OpenOptions{SRTP: SRTPModeSDES}, SRTPSuite},
		{"dtls", SRTPModeDTLS, OpenOptions{SRTP: SRTPModeDTLS}, SRTPSuite},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newTestFactory(t)

			transport := sdp.TransportSAVP
			if c.mode == SRTPModeDTLS {
				transport = sdp.TransportTLSSAVP
			}

			a := openSession(t, f, OpenOptions{Codecs: []Codec{PCMA}, SRTP: c.mode, Transport: transport})
			offer := offer5939(t, a.Offer())

			opts := c.answer
			opts.Codecs = []Codec{PCMA}
			opts.AnswerTo = offer
			b := openSession(t, f, opts)

			if err := a.Start(StartOptions{RemoteSDP: b.Offer(), ToneHz: 440}); err != nil {
				t.Fatal(err)
			}

			if err := b.Start(StartOptions{RemoteSDP: offer, ToneHz: 1000}); err != nil {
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
			}{{"offerer", sa}, {"answerer", sb}} {
				if x.st.SRTP != c.srtp || x.st.SRTPReceivedPackets < 10 || x.st.SRTPFailedPackets != 0 {
					t.Errorf("%s: srtp %q расшифровано %d не расшифровано %d", x.name, x.st.SRTP, x.st.SRTPReceivedPackets, x.st.SRTPFailedPackets)
				}
			}
		})
	}

	// ответ RTP/AVP + a=crypto без a=acfg: answerer работает открыто (как и offerer при bypass)
	f := newTestFactory(t)
	a := openSession(t, f, OpenOptions{Codecs: []Codec{PCMA}})
	srtpOffer := offer5939(t, openSession(t, f, OpenOptions{SRTP: SRTPModeSDES, Transport: sdp.TransportSAVP}).Offer())

	// порт и адрес — от открытого сеанса a, RFC 5939-атрибуты — от SRTP-сеанса
	srtpAudio := parseOwnText(t, srtpOffer)
	offer := strings.Replace(srtpOffer, "m=audio "+strconv.Itoa(srtpAudio.Port)+" ", "m=audio "+strconv.Itoa(a.Port())+" ", 1)

	b := openSession(t, f, OpenOptions{Codecs: []Codec{PCMA}, SRTP: SRTPModeSDES, AnswerTo: offer, Transport: "RTP/AVP", AnswerMangle: MangleACfgMissing})

	if err := a.Start(StartOptions{RemoteSDP: b.Offer(), ToneHz: 440}); err != nil {
		t.Fatal(err)
	}

	if err := b.Start(StartOptions{RemoteSDP: offer, ToneHz: 1000}); err != nil {
		t.Fatal(err)
	}

	time.Sleep(300 * time.Millisecond)

	sa, sb := a.Stop(), b.Stop()

	if sb.SRTP != "" || !b.SRTPFallback() || sb.ReceivedPackets < 10 || sa.ReceivedPackets < 10 || sb.BadPackets != 0 {
		t.Errorf("a: принято %d; b: srtp %q fallback %v принято %d мусор %d", sa.ReceivedPackets, sb.SRTP, b.SRTPFallback(), sb.ReceivedPackets, sb.BadPackets)
	}
}

// parseOwnText разбирает SDP и возвращает аудио-секцию
func parseOwnText(t *testing.T, text string) *sdp.Media {
	t.Helper()

	desc, err := sdp.Parse(text)
	if err != nil {
		t.Fatal(err)
	}

	audio, err := desc.Audio()
	if err != nil {
		t.Fatal(err)
	}

	return audio
}
