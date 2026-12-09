package rtp

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"tester_mm/internal/sdp"
)

// plainPacket собирает открытый RTP-пакет PCMA с заданным номером
func plainPacket(seq uint16, payload []byte) []byte {
	packet := make([]byte, headerLen+len(payload))
	Header{PayloadType: 8, Seq: seq, Timestamp: uint32(seq) * 160, SSRC: 0x11223344}.put(packet)
	copy(packet[headerLen:], payload)

	return packet
}

func TestGenSDESKey(t *testing.T) {
	key, err := GenSDESKey()
	if err != nil {
		t.Fatal(err)
	}

	raw, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(raw) != 30 || len(key) != 40 {
		t.Fatalf("ключ %q: %d байт, err %v (ожидалось 30 байт, 40 символов base64 с паддингом)", key, len(raw), err)
	}

	other, _ := GenSDESKey()
	if other == key {
		t.Error("два ключа совпали")
	}
}

func TestSRTPEncryptDecrypt(t *testing.T) {
	key, _ := GenSDESKey()

	tx, err := NewSRTPContext(key)
	if err != nil {
		t.Fatal(err)
	}

	rx, err := NewSRTPContext(key)
	if err != nil {
		t.Fatal(err)
	}

	payload := bytes.Repeat([]byte{0xD5}, 160)

	for seq := uint16(65530); seq != 10; seq++ { // с переходом номера через 0 (ROC)
		plain := plainPacket(seq, payload)

		encrypted, err := tx.EncryptRTP(nil, plain, nil)
		if err != nil {
			t.Fatal(err)
		}

		if len(encrypted) != len(plain)+srtpAuthTagLen {
			t.Fatalf("длина SRTP %d, ожидалась %d", len(encrypted), len(plain)+srtpAuthTagLen)
		}

		if bytes.Equal(encrypted[headerLen:len(plain)], payload) {
			t.Fatal("нагрузка не зашифрована")
		}

		decrypted, err := rx.DecryptRTP(nil, encrypted, nil)
		if err != nil {
			t.Fatalf("seq %d: %v", seq, err)
		}

		if !bytes.Equal(decrypted, plain) {
			t.Fatalf("seq %d: после расшифровки пакет не совпал", seq)
		}
	}
}

func TestSRTPForeignKeyFails(t *testing.T) {
	keyA, _ := GenSDESKey()
	keyB, _ := GenSDESKey()

	tx, _ := NewSRTPContext(keyA)
	rx, _ := NewSRTPContext(keyB)

	encrypted, err := tx.EncryptRTP(nil, plainPacket(1, make([]byte, 160)), nil)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := rx.DecryptRTP(nil, encrypted, nil); err == nil {
		t.Error("пакет с чужим ключом расшифровался")
	}

	// открытый RTP на SRTP-приёмник тоже не проходит проверку подлинности
	if _, err := rx.DecryptRTP(nil, plainPacket(2, make([]byte, 160)), nil); err == nil {
		t.Error("открытый RTP прошёл расшифровку")
	}
}

// Ключ с нулевыми байтами в середине (на этом ломался MSR: обрезка по 0x00) должен работать целиком
func TestSRTPKeyWithZeroByte(t *testing.T) {
	raw := make([]byte, 30)
	for i := range raw {
		raw[i] = byte(i + 1)
	}

	raw[5], raw[20] = 0, 0
	key := base64.StdEncoding.EncodeToString(raw)

	tx, err := NewSRTPContext(key)
	if err != nil {
		t.Fatal(err)
	}

	rx, _ := NewSRTPContext(key)

	plain := plainPacket(100, []byte("hello srtp"))
	encrypted, _ := tx.EncryptRTP(nil, plain, nil)

	if decrypted, err := rx.DecryptRTP(nil, encrypted, nil); err != nil || !bytes.Equal(decrypted, plain) {
		t.Errorf("ключ с 0x00: %v", err)
	}

	// ключ, обрезанный по первому нулю, — уже другой (и короткий) ключ
	if _, err := NewSRTPContext(base64.StdEncoding.EncodeToString(raw[:5])); err == nil {
		t.Error("короткий ключ принят")
	}
}

func TestNewSRTPContextErrors(t *testing.T) {
	for _, key := range []string{"", "не base64!", base64.StdEncoding.EncodeToString(make([]byte, 46))} {
		if _, err := NewSRTPContext(key); err == nil {
			t.Errorf("ключ %q принят", key)
		}
	}

	// без паддинга — допустимо
	raw := base64.StdEncoding.EncodeToString(make([]byte, 30))
	if _, err := NewSRTPContext(strings.TrimRight(raw, "=")); err != nil {
		t.Errorf("ключ без паддинга: %v", err)
	}
}

func TestSelectCryptoBySuite(t *testing.T) {
	key, _ := GenSDESKey()

	lines := []sdp.CryptoLine{
		{Tag: 1, Suite: "AES_256_CM_HMAC_SHA1_80", KeyB64: "x"},
		{Tag: 2, Suite: "AES_CM_128_HMAC_SHA1_32", KeyB64: "y"},
		{Tag: 3, Suite: "aes_cm_128_hmac_sha1_80", KeyB64: key},
		{Tag: 4, Suite: "AES_CM_128_HMAC_SHA1_80", KeyB64: "z"},
	}

	line, ok := SelectCrypto(lines, SRTPSuite)
	if !ok || line.Tag != 3 {
		t.Fatalf("выбрана строка %+v (%v), ожидался тег 3", line, ok)
	}

	if _, line, err := NewSRTPFromCrypto(lines, SRTPSuite); err != nil || line.Tag != 3 {
		t.Errorf("NewSRTPFromCrypto: %+v, %v", line, err)
	}

	if _, _, err := NewSRTPFromCrypto(lines[:2], SRTPSuite); err == nil || !strings.Contains(err.Error(), "AES_CM_128_HMAC_SHA1_32") {
		t.Errorf("нет нужного suite: %v", err)
	}

	if _, _, err := NewSRTPFromCrypto(nil, SRTPSuite); err == nil || !strings.Contains(err.Error(), "нет a=crypto") {
		t.Errorf("нет a=crypto: %v", err)
	}
}

func TestOpenSRTPOffer(t *testing.T) {
	factory, err := NewFactory("127.0.0.1", 24000, 24999)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := factory.Open(OpenOptions{SRTP: "zrtp"}); err == nil {
		t.Error("неизвестный режим srtp принят")
	}

	if _, err := factory.Open(OpenOptions{SRTP: SRTPModeSDES, Offer: "v=0\r\nm=audio 24500 RTP/AVP 0\r\n"}); err == nil {
		t.Error("srtp с готовым SDP принят")
	}

	session, err := factory.Open(OpenOptions{SRTP: SRTPModeSDES})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Stop()

	desc, _ := sdp.Parse(session.Offer())
	audio, _ := desc.Audio()

	if len(audio.Crypto) != 1 || audio.Crypto[0].Tag != 1 || audio.Crypto[0].Suite != SRTPSuite || audio.Crypto[0].KeyB64 != session.srtpKey {
		t.Errorf("a=crypto в offer: %+v", audio.Crypto)
	}

	// SRTP включён, свой offer RTP/SAVP, а в SDP удалённой стороны нет a=crypto — ошибка запуска
	// (при RTP/AVP — откат на открытый RTP, см. TestBestEffortFallback)
	savp, err := factory.Open(OpenOptions{SRTP: SRTPModeSDES, Transport: sdp.TransportSAVP})
	if err != nil {
		t.Fatal(err)
	}
	defer savp.Stop()

	plain := "v=0\r\nc=IN IP4 127.0.0.1\r\nm=audio 24998 RTP/SAVP 0\r\n"
	if err := savp.Start(StartOptions{RemoteSDP: plain}); err == nil || !strings.Contains(err.Error(), "нет a=crypto") {
		t.Errorf("старт без a=crypto: %v", err)
	}
}

// Удалённая сторона прислала a=crypto, а у нас SRTP выключен: поток открытый, отмечено в SRTPInfo
func TestPlainSessionIgnoresRemoteCrypto(t *testing.T) {
	factory, _ := NewFactory("127.0.0.1", 24000, 24999)

	session, err := factory.Open(OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Stop()

	key, _ := GenSDESKey()
	remote := "v=0\r\nc=IN IP4 127.0.0.1\r\nm=audio 24998 RTP/AVP 0\r\na=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:" + key + "\r\n"

	if err := session.Start(StartOptions{RemoteSDP: remote, ToneHz: 0}); err != nil {
		t.Fatal(err)
	}

	profile, _, ignored := session.SRTPInfo()
	if profile != "" || !ignored {
		t.Errorf("profile %q, ignored %v", profile, ignored)
	}

	session.handlePacket(plainPacket(1, make([]byte, 160)), time.Now())

	if st := session.Stats(); st.SRTP != "" || st.SRTPFailedPackets != 0 {
		t.Errorf("открытый поток: %+v", st)
	}
}

// Ответ на SRTP-offer (offer = ...): тег — из строки AES_CM_128_HMAC_SHA1_80 в offer, ключ — свой
func TestOpenSRTPAnswer(t *testing.T) {
	factory, err := NewFactory("127.0.0.1", 24000, 24999)
	if err != nil {
		t.Fatal(err)
	}

	key, _ := GenSDESKey()
	offer := "v=0\r\nc=IN IP4 127.0.0.1\r\nm=audio 24998 RTP/AVP 8\r\n" +
		"a=crypto:1 AES_256_CM_HMAC_SHA1_80 inline:" + key + key + "\r\n" +
		"a=crypto:3 AES_CM_128_HMAC_SHA1_32 inline:" + key + "\r\n" +
		"a=crypto:4 AES_CM_128_HMAC_SHA1_80 inline:" + key + "\r\n"

	session, err := factory.Open(OpenOptions{SRTP: SRTPModeSDES, AnswerTo: offer})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Stop()

	desc, _ := sdp.Parse(session.Offer())
	audio, _ := desc.Audio()

	if len(audio.Crypto) != 1 || audio.Crypto[0].Tag != 4 || audio.Crypto[0].Suite != SRTPSuite {
		t.Fatalf("a=crypto в ответе: %+v, ожидался тег 4 и %s", audio.Crypto, SRTPSuite)
	}

	if audio.Crypto[0].KeyB64 == key || audio.Crypto[0].KeyB64 != session.srtpKey {
		t.Errorf("в ответе должен быть свой ключ, а не ключ из offer: %q", audio.Crypto[0].KeyB64)
	}

	// rx-ключ берётся из того же offer по suite
	if err := session.Start(StartOptions{RemoteSDP: offer, ToneHz: 0}); err != nil {
		t.Fatal(err)
	}

	if profile, rxTag, _ := session.SRTPInfo(); profile != SRTPSuite || rxTag != 4 {
		t.Errorf("SRTPInfo: %q, тег %d", profile, rxTag)
	}
}

func TestOpenSRTPAnswerErrors(t *testing.T) {
	factory, _ := NewFactory("127.0.0.1", 24000, 24999)
	key, _ := GenSDESKey()

	cases := []struct {
		name string
		opts OpenOptions
		want string
	}{
		{"dtls на offer без a=fingerprint", OpenOptions{SRTP: SRTPModeDTLS, AnswerTo: "v=0\r\nm=audio 24998 RTP/AVP 8\r\n"}, "в offer нет a=fingerprint"},
		{"в offer нет a=crypto", OpenOptions{SRTP: SRTPModeSDES, AnswerTo: "v=0\r\nm=audio 24998 RTP/AVP 8\r\n"}, "в offer нет a=crypto"},
		{"в offer нет нужного suite", OpenOptions{SRTP: SRTPModeSDES,
			AnswerTo: "v=0\r\nm=audio 24998 RTP/AVP 8\r\na=crypto:2 AES_CM_128_HMAC_SHA1_32 inline:" + key + "\r\n"}, "нет a=crypto с " + SRTPSuite},
		{"в offer нет аудио", OpenOptions{SRTP: SRTPModeSDES, AnswerTo: "v=0\r\nm=video 24998 RTP/AVP 96\r\n"}, "offer"},
	}

	for _, c := range cases {
		session, err := factory.Open(c.opts)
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
