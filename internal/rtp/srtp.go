package rtp

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/pion/srtp/v3"

	"tester_mm/internal/sdp"
)

// SRTP по SDES (RFC 4568): ключи передаются в SDP строкой a=crypto, дальше шифрование локальное.
// На каждый сеанс два контекста: tx — свой ключ (из своего offer), rx — ключ из SDP удалённой стороны.
// MSR в answer возвращает не эхо нашего ключа, а СВОЙ ключ с нашим тегом.

const (
	// SRTPModeSDES — значение опции srtp в rtp_open
	SRTPModeSDES = "sdes"

	// SRTPSuite — единственный поддерживаемый набор: AES-CM 128 бит, HMAC-SHA1 с тегом 80 бит
	SRTPSuite = "AES_CM_128_HMAC_SHA1_80"

	// sdesTag — тег, с которым тестер предлагает свою строку a=crypto
	sdesTag = 1

	srtpKeyLen  = 16
	srtpSaltLen = 14

	// srtpAuthTagLen — длина HMAC-трейлера у AES_CM_128_HMAC_SHA1_80
	srtpAuthTagLen = 10
)

// GenSDESKey возвращает новый мастер-ключ с солью (30 случайных байт) в base64 с паддингом, как в a=crypto
func GenSDESKey() (string, error) {
	raw := make([]byte, srtpKeyLen+srtpSaltLen)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("srtp: генерация ключа: %w", err)
	}

	return base64.StdEncoding.EncodeToString(raw), nil
}

// NewSRTPContext создаёт контекст AES_CM_128_HMAC_SHA1_80 из ключа a=crypto (base64 от 16 байт ключа и 14 байт соли)
func NewSRTPContext(keyB64 string) (*srtp.Context, error) {
	raw, err := base64.StdEncoding.DecodeString(keyB64)
	if err != nil {
		// некоторые реализации опускают паддинг
		if raw, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(keyB64, "=")); err != nil {
			return nil, fmt.Errorf("srtp: ключ не base64: %w", err)
		}
	}

	if len(raw) != srtpKeyLen+srtpSaltLen {
		return nil, fmt.Errorf("srtp: длина ключа %d байт, для %s нужно %d", len(raw), SRTPSuite, srtpKeyLen+srtpSaltLen)
	}

	ctx, err := srtp.CreateContext(raw[:srtpKeyLen], raw[srtpKeyLen:], srtp.ProtectionProfileAes128CmHmacSha1_80)
	if err != nil {
		return nil, fmt.Errorf("srtp: %w", err)
	}

	return ctx, nil
}

// SelectCrypto выбирает строку a=crypto по suite (без учёта регистра), а не по тегу:
// в answer MSR ставит наш тег, а в offer MM строк может быть несколько с разными suite.
func SelectCrypto(lines []sdp.CryptoLine, suite string) (sdp.CryptoLine, bool) {
	for _, line := range lines {
		if strings.EqualFold(line.Suite, suite) {
			return line, true
		}
	}

	return sdp.CryptoLine{}, false
}

// NewSRTPFromCrypto создаёт контекст из подходящей строки a=crypto удалённого SDP
func NewSRTPFromCrypto(lines []sdp.CryptoLine, suite string) (*srtp.Context, sdp.CryptoLine, error) {
	line, ok := SelectCrypto(lines, suite)
	if !ok {
		if len(lines) == 0 {
			return nil, sdp.CryptoLine{}, fmt.Errorf("srtp: в SDP удалённой стороны нет a=crypto")
		}

		suites := make([]string, len(lines))
		for i, l := range lines {
			suites[i] = l.Suite
		}

		return nil, sdp.CryptoLine{}, fmt.Errorf("srtp: в SDP удалённой стороны нет a=crypto с %s (есть: %s)",
			suite, strings.Join(suites, ", "))
	}

	ctx, err := NewSRTPContext(line.KeyB64)
	if err != nil {
		return nil, line, err
	}

	return ctx, line, nil
}

// answerCryptoTag находит в SDP-offer удалённой стороны строку a=crypto с AES_CM_128_HMAC_SHA1_80
// и возвращает её тег: по RFC 4568 ответ повторяет тег и suite выбранной строки offer, ключ — свой
func answerCryptoTag(offer string) (int, error) {
	desc, err := sdp.Parse(offer)
	if err != nil {
		return 0, fmt.Errorf("rtp: offer: %w", err)
	}

	audio, err := desc.Audio()
	if err != nil {
		return 0, fmt.Errorf("rtp: offer: %w", err)
	}

	line, ok := SelectCrypto(audio.Crypto, SRTPSuite)
	if !ok {
		if len(audio.Crypto) == 0 {
			return 0, fmt.Errorf("rtp: в offer нет a=crypto, ответить с шифрованием нельзя")
		}

		return 0, fmt.Errorf("rtp: в offer нет a=crypto с %s", SRTPSuite)
	}

	return line.Tag, nil
}
