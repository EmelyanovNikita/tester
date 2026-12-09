package sdp

import (
	"strings"
	"testing"
)

// Ответ MM на ChannelAdd из реального прогона
const realAnswer = "v=0\r\no=- 560971606 560971606 IN IP4 127.0.0.1\r\ns=\r\nt=0 0\r\nm=audio 12352 RTP/AVP 0\r\nc=IN IP4 0.0.0.0\r\nb=AS:62\r\na=sendrecv\r\na=rtpmap:0 PCMU/8000/1\r\na=ptime:10\r\n"

func TestParseRealAnswer(t *testing.T) {
	desc, err := Parse(realAnswer)
	if err != nil {
		t.Fatal(err)
	}

	audio, err := desc.Audio()
	if err != nil {
		t.Fatal(err)
	}

	if audio.Port != 12352 || audio.Addr != "0.0.0.0" || audio.PTime != 10 || audio.Direction != "sendrecv" {
		t.Errorf("неверно разобран раздел: %+v", audio)
	}

	if len(audio.Payloads) != 1 || audio.Payloads[0] != 0 {
		t.Errorf("payloads: %v", audio.Payloads)
	}

	if c := audio.Codecs[0]; c.Name != "PCMU" || c.ClockRate != 8000 || c.Channels != 1 {
		t.Errorf("кодек: %+v", c)
	}
}

func TestSessionLevelAndOverrides(t *testing.T) {
	text := "v=0\r\nc=IN IP4 10.0.0.1\r\na=recvonly\r\nt=0 0\r\n" +
		"m=audio 4000 RTP/AVP 8 0\r\n" +
		"m=video 5000 RTP/AVP 96\r\nc=IN IP4 10.0.0.2\r\na=sendonly\r\na=rtpmap:96 H264/90000\r\n"

	desc, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}

	audio, _ := desc.Audio()
	if audio.Addr != "10.0.0.1" || audio.Direction != "recvonly" {
		t.Errorf("сессионные c= и направление не применились: %+v", audio)
	}

	// статические кодеки известны и без rtpmap
	if audio.Codecs[8].Name != "PCMA" || audio.Codecs[0].Name != "PCMU" {
		t.Errorf("статические кодеки: %+v", audio.Codecs)
	}

	if audio.Payloads[0] != 8 {
		t.Errorf("порядок payload должен сохраняться: %v", audio.Payloads)
	}

	video := desc.Media[1]
	if video.Addr != "10.0.0.2" || video.Direction != "sendonly" || video.Codecs[96].Name != "H264" {
		t.Errorf("video: %+v", video)
	}
}

func TestParseErrorsAndTolerance(t *testing.T) {
	if _, err := Parse("m=audio abc RTP/AVP 0\r\n"); err == nil {
		t.Error("неверный порт должен давать ошибку")
	}

	if _, err := Parse("m=audio 100\r\n"); err == nil {
		t.Error("короткая строка m= должна давать ошибку")
	}

	desc, err := Parse("мусор\r\nx\r\n\r\nm=audio 100 RTP/AVP 0\r\na=rtpmap:bad\r\na=ptime:zzz\r\n")
	if err != nil {
		t.Fatal(err)
	}

	audio, _ := desc.Audio()
	if audio.PTime != 0 || audio.Addr != "" {
		t.Errorf("некорректные атрибуты должны игнорироваться: %+v", audio)
	}

	empty, _ := Parse("v=0\r\n")
	if _, err := empty.Audio(); err == nil {
		t.Error("без m=audio Audio() должен возвращать ошибку")
	}
}

func TestOfferRoundTrip(t *testing.T) {
	offer := Offer{
		IP:   "192.168.1.5",
		Port: 20000,
		Codecs: []PayloadCodec{
			{PayloadType: 0, Codec: Codec{"PCMU", 8000, 1}},
			{PayloadType: 8, Codec: Codec{"PCMA", 8000, 1}},
		},
		PTime: 20,
	}

	text := offer.String()
	if !strings.Contains(text, "\r\n") || !strings.Contains(text, "m=audio 20000 RTP/AVP 0 8\r\n") {
		t.Fatalf("неожиданный SDP:\n%s", text)
	}

	desc, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}

	audio, _ := desc.Audio()
	if audio.Port != 20000 || audio.Addr != "192.168.1.5" || audio.PTime != 20 ||
		len(audio.Payloads) != 2 || audio.Codecs[8].Name != "PCMA" {
		t.Errorf("после разбора: %+v", audio)
	}
}

func TestParseVideoFmtpRTCP(t *testing.T) {
	text := "v=0\r\nc=IN IP4 10.0.0.1\r\nt=0 0\r\nm=audio 4000 RTP/AVP 8\r\n" +
		"m=video 4002 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\na=fmtp:96 packetization-mode=1\r\na=rtcp:5003 IN IP4 10.0.0.1\r\na=rtcp-fb:* nack pli\r\n"

	desc, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}

	video, err := desc.Video()
	if err != nil {
		t.Fatal(err)
	}

	if video.Port != 4002 || video.Codecs[96].Name != "H264" || video.Fmtp[96] != "packetization-mode=1" || video.RTCPPort != 5003 {
		t.Errorf("m=video: %+v", video)
	}

	if audio, _ := desc.Audio(); audio.RTCPPort != 0 || len(audio.Fmtp) != 0 {
		t.Errorf("a=rtcp и a=fmtp видео не должны попасть в аудио: %+v", audio)
	}

	if _, err := (&Description{}).Video(); err == nil {
		t.Error("ожидалась ошибка: нет m=video")
	}
}

func TestVideoSectionAndAppend(t *testing.T) {
	section := VideoSection{
		Port:      6000,
		Codec:     PayloadCodec{PayloadType: 97, Codec: Codec{Name: "H264", ClockRate: 90000}, Fmtp: "packetization-mode=1"},
		RTCPFbPLI: true,
	}.String()

	want := "m=video 6000 RTP/AVP 97\r\na=rtpmap:97 H264/90000\r\na=fmtp:97 packetization-mode=1\r\na=rtcp-fb:* nack pli\r\na=sendrecv\r\n"
	if section != want {
		t.Errorf("раздел:\n%q\nожидалось:\n%q", section, want)
	}

	// база с LF и без перевода строки в конце: всё приводится к CRLF
	got := AppendSection("v=0\nm=audio 4000 RTP/AVP 0", section)
	if got != "v=0\r\nm=audio 4000 RTP/AVP 0\r\n"+want {
		t.Errorf("AppendSection: %q", got)
	}
}

// ===== SRTP: a=crypto, a=fingerprint, a=setup =====

func TestParseCrypto(t *testing.T) {
	// offer MSR через MM: несколько suite, lifetime, MKI и параметры сеанса
	text := "v=0\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio 4000 RTP/AVP 8\r\na=rtpmap:8 PCMA/8000\r\n" +
		"a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:WVNfX19zZW1jdGwgKCkgewkyMjA7fQp9CnVubGVz|2^20|1:4\r\n" +
		"a=crypto:2 AES_CM_128_HMAC_SHA1_32 inline:NzB4d1BINUAvLEw6UzF3WSJ+PSdFcGdUJShpX1Zj|2^20 KDR=1 UNENCRYPTED_SRTCP\r\n" +
		"a=crypto:3 AES_256_CM_HMAC_SHA1_80 inline:QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVphYmNkZWZnaGlqa2xtbm9wcXJzdHV2\r\n" +
		"a=crypto:x BROKEN inline:abc\r\n" +
		"a=crypto:5 AES_CM_128_HMAC_SHA1_80 key:abc\r\n" +
		"a=crypto:6 AES_CM_128_HMAC_SHA1_80\r\n" +
		"a=fingerprint:sha-256 AB:CD:EF\r\n" +
		"a=setup:actpass\r\n"

	desc, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}

	audio, _ := desc.Audio()

	want := []CryptoLine{
		{1, "AES_CM_128_HMAC_SHA1_80", "WVNfX19zZW1jdGwgKCkgewkyMjA7fQp9CnVubGVz", ""},
		{2, "AES_CM_128_HMAC_SHA1_32", "NzB4d1BINUAvLEw6UzF3WSJ+PSdFcGdUJShpX1Zj", ""},
		{3, "AES_256_CM_HMAC_SHA1_80", "QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVphYmNkZWZnaGlqa2xtbm9wcXJzdHV2", ""},
	}

	if len(audio.Crypto) != len(want) {
		t.Fatalf("строк a=crypto: %d, ожидалось %d (некорректные пропускаются): %+v", len(audio.Crypto), len(want), audio.Crypto)
	}

	for i := range want {
		if audio.Crypto[i] != want[i] {
			t.Errorf("a=crypto %d: %+v, ожидалось %+v", i, audio.Crypto[i], want[i])
		}
	}

	if audio.FingerprintAlgo != "sha-256" || audio.Fingerprint != "AB:CD:EF" || audio.Setup != "actpass" {
		t.Errorf("fingerprint/setup: %q %q %q", audio.FingerprintAlgo, audio.Fingerprint, audio.Setup)
	}
}

func TestParseCryptoBelongsToMedia(t *testing.T) {
	text := "v=0\r\na=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:c2Vzc2lvbg==\r\n" +
		"m=audio 4000 RTP/AVP 0\r\na=crypto:7 AES_CM_128_HMAC_SHA1_80 inline:YXVkaW8=\r\n" +
		"m=video 5000 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\n"

	desc, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}

	// a=crypto на уровне сессии не определён в RFC 4568: игнорируется
	if audio, _ := desc.Audio(); len(audio.Crypto) != 1 || audio.Crypto[0].Tag != 7 || audio.Crypto[0].KeyB64 != "YXVkaW8=" {
		t.Errorf("crypto audio: %+v", audio.Crypto)
	}

	if video, _ := desc.Video(); len(video.Crypto) != 0 {
		t.Errorf("crypto video: %+v", video.Crypto)
	}
}

func TestOfferWithCrypto(t *testing.T) {
	offer := Offer{
		IP:     "127.0.0.1",
		Port:   20000,
		PTime:  20,
		Codecs: []PayloadCodec{{PayloadType: 8, Codec: Codec{"PCMA", 8000, 1}}, {PayloadType: 101, Codec: Codec{"telephone-event", 8000, 1}, Fmtp: "0-16"}},
		Crypto: []CryptoLine{{1, "AES_CM_128_HMAC_SHA1_80", "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwd", ""}},
	}

	text := offer.String()

	// m-строка остаётся RTP/AVP; a=crypto после rtpmap/fmtp/ptime и до направления
	wantOrder := []string{
		"m=audio 20000 RTP/AVP 8 101\r\n",
		"a=fmtp:101 0-16\r\n",
		"a=ptime:20\r\n",
		"a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwd\r\n",
		"a=sendrecv\r\n",
	}

	pos := -1

	for _, want := range wantOrder {
		i := strings.Index(text, want)
		if i < 0 || i < pos {
			t.Fatalf("нет %q или порядок нарушен:\n%s", want, text)
		}

		pos = i
	}

	// round-trip: собранный SDP разбирается обратно в те же строки
	desc, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}

	audio, _ := desc.Audio()
	if len(audio.Crypto) != 1 || audio.Crypto[0] != offer.Crypto[0] || audio.Proto != "RTP/AVP" {
		t.Errorf("round-trip: %+v, proto %s", audio.Crypto, audio.Proto)
	}

	// без Crypto строк a=crypto нет
	offer.Crypto = nil
	if strings.Contains(offer.String(), "a=crypto") {
		t.Error("a=crypto без SRTP")
	}
}

func TestOfferWithFingerprint(t *testing.T) {
	const fp = "AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89:AB:CD:EF:01:23:45:67:89"

	offer := Offer{
		IP:              "127.0.0.1",
		Port:            20000,
		PTime:           20,
		Codecs:          []PayloadCodec{{PayloadType: 8, Codec: Codec{"PCMA", 8000, 1}}},
		FingerprintAlgo: "sha-256",
		Fingerprint:     fp,
		Setup:           "actpass",
	}

	text := offer.String()

	// DTLS-offer: m-строка RTP/AVP, fingerprint и setup до направления, a=crypto нет (иначе MM выберет SDES)
	wantOrder := []string{
		"m=audio 20000 RTP/AVP 8\r\n",
		"a=ptime:20\r\n",
		"a=fingerprint:sha-256 " + fp + "\r\n",
		"a=setup:actpass\r\n",
		"a=sendrecv\r\n",
	}

	pos := -1

	for _, want := range wantOrder {
		i := strings.Index(text, want)
		if i < 0 || i < pos {
			t.Fatalf("нет %q или порядок нарушен:\n%s", want, text)
		}

		pos = i
	}

	if strings.Contains(text, "a=crypto") {
		t.Errorf("в DTLS-offer есть a=crypto:\n%s", text)
	}

	desc, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}

	audio, _ := desc.Audio()
	if audio.FingerprintAlgo != "sha-256" || audio.Fingerprint != fp || audio.Setup != "actpass" || len(audio.Crypto) != 0 {
		t.Errorf("round-trip: algo %q fp %q setup %q crypto %v", audio.FingerprintAlgo, audio.Fingerprint, audio.Setup, audio.Crypto)
	}

	// без fingerprint a=setup печатается сам по себе (заведомо неверный DTLS-ответ для негативных проверок)
	offer.Fingerprint = ""
	if text := offer.String(); strings.Contains(text, "a=fingerprint") || !strings.Contains(text, "a=setup:actpass\r\n") {
		t.Errorf("a=setup без a=fingerprint:\n%s", text)
	}

	// ни того ни другого — открытый SDP
	offer.Setup = ""
	if text := offer.String(); strings.Contains(text, "a=fingerprint") || strings.Contains(text, "a=setup") {
		t.Errorf("a=fingerprint/a=setup без DTLS:\n%s", text)
	}
}

// Ответ MM при DTLS: fingerprint MSR в верхнем регистре, setup роли MSR, m-строка RTP/AVP
func TestParseDTLSAnswer(t *testing.T) {
	answer := "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=\r\nt=0 0\r\nm=audio 12352 RTP/AVP 8\r\nc=IN IP4 127.0.0.1\r\n" +
		"a=sendrecv\r\na=rtpmap:8 PCMA/8000/1\r\na=fingerprint:SHA-256 0A:1B:2C\r\na=setup:passive\r\n"

	desc, err := Parse(answer)
	if err != nil {
		t.Fatal(err)
	}

	audio, _ := desc.Audio()
	if audio.FingerprintAlgo != "SHA-256" || audio.Fingerprint != "0A:1B:2C" || audio.Setup != "passive" || audio.Proto != "RTP/AVP" {
		t.Errorf("algo %q fp %q setup %q proto %q", audio.FingerprintAlgo, audio.Fingerprint, audio.Setup, audio.Proto)
	}
}

// Offer RFC 5939 с a=creq: крипто уходит в a=acap, основная конфигурация RTP/AVP; разбор a=creq и a=csup
func TestCapNegOfferCReq(t *testing.T) {
	sdes := Offer{IP: "10.0.0.1", Port: 4000, Codecs: []PayloadCodec{{PayloadType: 8, Codec: Codec{Name: "PCMA", ClockRate: 8000}}},
		Crypto:       []CryptoLine{{Tag: 1, Suite: "AES_CM_128_HMAC_SHA1_80", KeyB64: "KEY"}},
		CapTransport: TransportSAVP, SessionCReq: []string{"foo"}, CReq: []string{"cap-v0"}}

	text := sdes.String()

	for _, want := range []string{"m=audio 4000 RTP/AVP 8\r\n", "a=tcap:1 RTP/SAVP\r\n",
		"a=acap:1 crypto:1 AES_CM_128_HMAC_SHA1_80 inline:KEY\r\n", "a=pcfg:1 t=1 a=1\r\n", "t=0 0\r\na=creq:foo\r\n",
		"a=creq:cap-v0\r\n"} {
		if !strings.Contains(text, want) {
			t.Fatalf("нет %q в\n%s", want, text)
		}
	}

	if strings.Contains(text, "a=crypto:") {
		t.Fatalf("a=crypto вне a=acap:\n%s", text)
	}

	dtls := Offer{IP: "10.0.0.1", Port: 4000, Codecs: sdes.Codecs, FingerprintAlgo: "sha-256", Fingerprint: "AA:BB",
		Setup: "actpass", CapTransport: TransportTLSSAVP}

	text = dtls.String()

	for _, want := range []string{"a=tcap:1 UDP/TLS/RTP/SAVP\r\n", "a=acap:1 fingerprint:sha-256 AA:BB\r\n",
		"a=acap:2 setup:actpass\r\n", "a=pcfg:1 t=1 a=1,2\r\n"} {
		if !strings.Contains(text, want) {
			t.Fatalf("нет %q в\n%s", want, text)
		}
	}

	desc, err := Parse("v=0\r\na=csup:cap-v0\r\na=creq:x\r\nm=audio 1 RTP/SAVP 8\r\na=csup:cap-v0\r\na=creq:\r\n")
	if err != nil {
		t.Fatal(err)
	}

	audio := desc.Media[0]

	if len(desc.SessionCSup) != 1 || desc.SessionCSup[0] != "cap-v0" || len(desc.SessionCReq) != 1 ||
		len(audio.CSup) != 1 || audio.CSup[0] != "cap-v0" || len(audio.CReq) != 1 || audio.CReq[0] != "" {
		t.Fatalf("csup/creq: %+v %+v %+v %+v", desc.SessionCSup, desc.SessionCReq, audio.CSup, audio.CReq)
	}
}

// TestOfferSessionLevel проверяет a=fingerprint/a=setup и a=acap на уровне сессии (до m=)
func TestOfferSessionLevel(t *testing.T) {
	codecs := []PayloadCodec{{PayloadType: 8, Codec: Codec{Name: "PCMA", ClockRate: 8000}}}
	session := func(text string) string { return text[:strings.Index(text, "m=audio")] }
	media := func(text string) string { return text[strings.Index(text, "m=audio"):] }

	// DTLS без RFC 5939: fingerprint и setup — только на уровне сессии
	dtls := Offer{IP: "10.0.0.1", Port: 4000, Codecs: codecs, Transport: TransportTLSSAVP, FingerprintAlgo: "sha-256",
		Fingerprint: "AA:BB", Setup: "actpass", DTLSSessionLevel: true}
	text := dtls.String()

	if !strings.Contains(session(text), "a=fingerprint:sha-256 AA:BB\r\na=setup:actpass\r\n") ||
		strings.Contains(media(text), "a=fingerprint") || strings.Contains(media(text), "a=setup") {
		t.Fatalf("fingerprint/setup не на уровне сессии:\n%s", text)
	}

	// RFC 5939 как в примере RFC 5763 §7.1: fingerprint/setup на уровне сессии, a=pcfg только с транспортом
	dtls.Transport, dtls.CapTransport = "", TransportTLSSAVP
	text = dtls.String()

	if !strings.Contains(media(text), "a=pcfg:1 t=1\r\n") || strings.Contains(text, "a=acap") {
		t.Fatalf("ожидался a=pcfg:1 t=1 без a=acap:\n%s", text)
	}

	// a=acap на уровне сессии, a=pcfg аудио ссылается на них
	dtls.DTLSSessionLevel, dtls.ACapSessionLevel = false, true
	text = dtls.String()

	if !strings.Contains(session(text), "a=acap:1 fingerprint:sha-256 AA:BB\r\na=acap:2 setup:actpass\r\n") ||
		strings.Contains(media(text), "a=acap") || !strings.Contains(media(text), "a=pcfg:1 t=1 a=1,2\r\n") {
		t.Fatalf("a=acap не на уровне сессии:\n%s", text)
	}
}
