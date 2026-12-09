package rtp

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"tester_mm/internal/sdp"
)

// Ответ тестера на SDP-offer удалённой стороны (плечо B: offer MM из ChannelAdd без SDP).
// Профиль m-строки ответа повторяет профиль offer (RFC 3264 §6), если он не задан явно.
// SDES (RFC 4568 §5.1.2): ровно одна строка a=crypto с тегом и suite выбранной строки offer и своим ключом.
// DTLS (RFC 5763 §5): свой a=fingerprint и a=setup:active (по умолчанию) или passive.
// Порча ответа (AnswerMangle) нужна для проверки отказов MM (RC_INVALID_SDP).

// Порча ответа на offer: значения опции answer_mangle
const (
	// MangleCryptoWrongTag — SDES-ответ с тегом, которого не было в offer (наибольший тег offer + 1)
	MangleCryptoWrongTag = "crypto_wrong_tag"
	// MangleCryptoTwo — SDES-ответ с двумя строками a=crypto (вторая — с другим тегом из offer и другим ключом)
	MangleCryptoTwo = "crypto_two"
	// MangleNoFingerprint — DTLS-ответ без a=fingerprint (a=setup остаётся)
	MangleNoFingerprint = "no_fingerprint"
	// MangleNoSetup — DTLS-ответ без a=setup (a=fingerprint остаётся)
	MangleNoSetup = "no_setup"
	// MangleFingerprintWrong — DTLS-ответ с a=fingerprint, который не совпадает с сертификатом тестера
	// (хэндшейк идёт настоящим сертификатом: MSR должен его отвергнуть, RFC 5763 §5)
	MangleFingerprintWrong = "fingerprint_wrong"
	// MangleACfgWrongCfg — ответ на offer RFC 5939 с a=acfg, номер конфигурации которого не было в a=pcfg offer
	MangleACfgWrongCfg = "acfg_wrong_cfg"
	// MangleACfgWrongACap — a=acfg с номером a=acap, которого не было в offer (вместо последнего выбранного)
	MangleACfgWrongACap = "acfg_wrong_acap"
	// MangleACfgMissing — ответ на выбранную потенциальную конфигурацию без a=acfg (крипто-атрибуты остаются)
	MangleACfgMissing = "acfg_missing"
	// MangleACfgTwo — две строки a=acfg (RFC 5939 §3.6.2: не больше одной в секции)
	MangleACfgTwo = "acfg_two"
)

// Mangles — допустимые значения answer_mangle
var Mangles = []string{MangleCryptoWrongTag, MangleCryptoTwo, MangleNoFingerprint, MangleNoSetup,
	MangleFingerprintWrong, MangleACfgWrongCfg, MangleACfgWrongACap, MangleACfgMissing, MangleACfgTwo}

// isACfgMangle — порча a=acfg ответа на offer RFC 5939
func isACfgMangle(mangle string) bool {
	switch mangle {
	case MangleACfgWrongCfg, MangleACfgWrongACap, MangleACfgMissing, MangleACfgTwo:
		return true
	}

	return false
}

// checkMangle проверяет, что порча ответа сочетается с режимом SRTP и что сеанс отвечает на offer
func checkMangle(mangle, srtpMode string, answering bool) error {
	if mangle == "" {
		return nil
	}

	if !answering {
		return errors.New("rtp: answer_mangle задаётся только вместе с offer (портится ответ на offer)")
	}

	switch mangle {
	case MangleCryptoWrongTag, MangleCryptoTwo:
		if srtpMode != SRTPModeSDES {
			return fmt.Errorf("rtp: answer_mangle %q задаётся только вместе с srtp = %q", mangle, SRTPModeSDES)
		}
	case MangleACfgWrongCfg, MangleACfgWrongACap, MangleACfgMissing, MangleACfgTwo:
		if srtpMode == "" {
			return fmt.Errorf("rtp: answer_mangle %q задаётся только вместе с srtp (портится a=acfg ответа SRTP)", mangle)
		}
	case MangleNoFingerprint, MangleNoSetup, MangleFingerprintWrong:
		if srtpMode != SRTPModeDTLS {
			return fmt.Errorf("rtp: answer_mangle %q задаётся только вместе с srtp = %q", mangle, SRTPModeDTLS)
		}
	default:
		return fmt.Errorf("rtp: answer_mangle: %q, допустимо: %s", mangle, strings.Join(Mangles, ", "))
	}

	return nil
}

// offerAudio разбирает SDP-offer удалённой стороны и возвращает его аудио-секцию
func offerAudio(offer string) (*sdp.Media, error) {
	desc, err := sdp.Parse(offer)
	if err != nil {
		return nil, fmt.Errorf("rtp: offer: %w", err)
	}

	audio, err := desc.Audio()
	if err != nil {
		return nil, fmt.Errorf("rtp: offer: %w", err)
	}

	return audio, nil
}

// chooseTransport выбирает профиль m-строки своего SDP: явно заданный, иначе при ответе — профиль offer,
// иначе RTP/AVP
func chooseTransport(transport string, answerTo *sdp.Media) (string, error) {
	if transport != "" {
		if !sdp.ValidTransport(transport) {
			return "", fmt.Errorf("rtp: transport: %q, допустимо: %s", transport, strings.Join(sdp.Transports, ", "))
		}

		return transport, nil
	}

	if answerTo != nil && answerTo.Proto != "" {
		return answerTo.Proto, nil
	}

	return sdp.TransportAVP, nil
}

// answerCrypto находит в offer строку a=crypto с AES_CM_128_HMAC_SHA1_80: по RFC 4568 ответ повторяет её тег
// и suite, ключ — свой
func answerCrypto(audio *sdp.Media) (sdp.CryptoLine, error) {
	line, ok := SelectCrypto(audio.Crypto, SRTPSuite)
	if !ok {
		if len(audio.Crypto) == 0 {
			return sdp.CryptoLine{}, errors.New("rtp: в offer нет a=crypto, ответить с шифрованием нельзя")
		}

		return sdp.CryptoLine{}, fmt.Errorf("rtp: в offer нет a=crypto с %s", SRTPSuite)
	}

	return line, nil
}

// sdesAnswerLines собирает строки a=crypto ответа на SDES-offer со своим ключом key, с учётом порчи mangle.
// Возвращает строки и тег, с которым идёт свой ключ (по нему MM выберет ключ MSR для отправки нам)
func sdesAnswerLines(audio *sdp.Media, key, mangle string) ([]sdp.CryptoLine, error) {
	chosen, err := answerCrypto(audio)
	if err != nil {
		return nil, err
	}

	own := sdp.CryptoLine{Tag: chosen.Tag, Suite: SRTPSuite, KeyB64: key}

	switch mangle {
	case MangleCryptoWrongTag:
		maxTag := 0
		for _, line := range audio.Crypto {
			maxTag = max(maxTag, line.Tag)
		}

		own.Tag = maxTag + 1

		return []sdp.CryptoLine{own}, nil
	case MangleCryptoTwo:
		second := sdp.CryptoLine{Tag: chosen.Tag + 1, Suite: SRTPSuite}

		// вторая строка — по возможности тоже из offer: тогда MM откажет именно за число строк, а не за тег
		for _, line := range audio.Crypto {
			if line.Tag != chosen.Tag {
				second = sdp.CryptoLine{Tag: line.Tag, Suite: line.Suite}
				break
			}
		}

		if second.KeyB64, err = GenSDESKey(); err != nil {
			return nil, err
		}

		return []sdp.CryptoLine{own, second}, nil
	}

	return []sdp.CryptoLine{own}, nil
}

// capChoice — потенциальная конфигурация offer RFC 5939, которую выбрал тестер-answerer
type capChoice struct {
	cfg   int   // номер a=pcfg
	tcap  int   // номер a=tcap
	acaps []int // номера a=acap выбранной альтернативы
}

// acfg собирает значение a=acfg выбранной конфигурации: "1 t=1 a=3"
func (c *capChoice) acfg() string {
	nums := make([]string, len(c.acaps))
	for i, n := range c.acaps {
		nums[i] = strconv.Itoa(n)
	}

	return fmt.Sprintf("%d t=%d a=%s", c.cfg, c.tcap, strings.Join(nums, ","))
}

// srtpProto — профиль a=tcap подходит режиму SRTP: RTP/SAVP(F) для sdes, UDP/TLS/RTP/SAVP(F) для dtls
func srtpProto(proto, srtpMode string) bool {
	proto = strings.TrimSuffix(strings.ToUpper(proto), "F")

	switch srtpMode {
	case SRTPModeSDES:
		return proto == sdp.TransportSAVP
	case SRTPModeDTLS:
		return proto == sdp.TransportTLSSAVP
	}

	return false
}

// chooseCapConfig выбирает в offer RFC 5939 (a=pcfg) первую потенциальную конфигурацию, подходящую режиму SRTP:
// профиль a=tcap — SRTP нужного вида, альтернатива a=acap — для sdes ровно одна a=crypto с AES_CM_128_HMAC_SHA1_80,
// для dtls — a=fingerprint (a=setup — по возможности). Возвращает выбор и секцию с подставленной конфигурацией
func chooseCapConfig(audio *sdp.Media, srtpMode string) (*capChoice, *sdp.Media, error) {
	for _, cfg := range audio.PCfg {
		for _, t := range cfg.T {
			if !srtpProto(audio.TCap[t], srtpMode) {
				continue
			}

			for _, alt := range cfg.A {
				derived, err := audio.WithCapConfig(t, alt)
				if err != nil {
					continue
				}

				ok := false

				switch srtpMode {
				case SRTPModeSDES:
					ok = len(derived.Crypto) == 1 && derived.Crypto[0].Suite == SRTPSuite
				case SRTPModeDTLS:
					ok = derived.Fingerprint != "" && len(derived.Crypto) == 0
				}

				if ok {
					return &capChoice{cfg: cfg.Num, tcap: t, acaps: alt}, &derived, nil
				}
			}
		}
	}

	return nil, nil, fmt.Errorf("rtp: в offer RFC 5939 нет потенциальной конфигурации для srtp = %q", srtpMode)
}

// acfgLines собирает строки a=acfg ответа на выбранную конфигурацию с учётом порчи mangle
func acfgLines(audio *sdp.Media, choice *capChoice, mangle string) []string {
	valid := choice.acfg()

	switch mangle {
	case MangleACfgMissing:
		return nil
	case MangleACfgTwo:
		return []string{valid, valid}
	case MangleACfgWrongCfg:
		maxCfg := 0
		for _, cfg := range audio.PCfg {
			maxCfg = max(maxCfg, cfg.Num)
		}

		wrong := *choice
		wrong.cfg = maxCfg + 1

		return []string{wrong.acfg()}
	case MangleACfgWrongACap:
		maxACap := 0
		for num := range audio.ACap {
			maxACap = max(maxACap, num)
		}

		wrong := *choice
		wrong.acaps = append(append([]int{}, choice.acaps[:len(choice.acaps)-1]...), maxACap+1)

		return []string{wrong.acfg()}
	}

	return []string{valid}
}

// wrongFingerprint портит fingerprint: меняет первую шестнадцатеричную цифру (формат и длина сохраняются)
func wrongFingerprint(fp string) string {
	if fp == "" {
		return fp
	}

	first := "0"
	if fp[0] == '0' {
		first = "1"
	}

	return first + fp[1:]
}
