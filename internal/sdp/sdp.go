// Package sdp разбирает и собирает ту часть SDP, которая нужна тестеру для RTP:
// адрес и порт аудио и видео, список кодеков, fmtp, ptime, порт RTCP, направление
// и атрибуты SRTP (a=crypto для SDES, a=fingerprint и a=setup для DTLS-SRTP).
package sdp

import (
	"fmt"
	"strconv"
	"strings"
)

// Codec — кодек из a=rtpmap (или статический по номеру payload type)
type Codec struct {
	Name      string // PCMU, PCMA, ...
	ClockRate int
	Channels  int
}

// Media — один раздел m= с учётом сессионных c= и a=
type Media struct {
	Type     string // audio, video, ...
	Port     int
	Proto    string
	Payloads []int // payload type в порядке предпочтения
	Codecs   map[int]Codec
	Addr     string // адрес из c=: медиа-уровня, иначе сессионного; пусто, если его нет
	PTime    int    // a=ptime, 0 если не задан
	// Direction: sendrecv (по умолчанию), sendonly, recvonly, inactive
	Direction string
	// Fmtp — параметры a=fmtp по номеру payload type
	Fmtp map[int]string
	// RTCPPort — порт из a=rtcp (RFC 3605); 0, если строки нет (тогда RTCP идёт на Port+1)
	RTCPPort int
	// Crypto — строки a=crypto (SDES, RFC 4568) в порядке появления
	Crypto []CryptoLine
	// FingerprintAlgo и Fingerprint — из a=fingerprint:<algo> <hex> (DTLS-SRTP); пусто, если строки нет
	FingerprintAlgo string
	Fingerprint     string
	// Setup — роль DTLS из a=setup (actpass, active, passive); пусто, если строки нет
	Setup string
	// Согласование возможностей SDP (RFC 5939): TCap — профили a=tcap по номеру (несколько профилей в одной
	// строке получают номера N, N+1, ...), ACap — атрибут из a=acap по номеру («crypto:1 AES_... inline:...»),
	// PCfg — потенциальные конфигурации a=pcfg, ACfg — значения a=acfg как есть (в ответе)
	TCap map[int]string
	ACap map[int]string
	PCfg []CapConfig
	ACfg []string
	// CSup и CReq — значения a=csup и a=creq уровня media (RFC 5939 §3.3), как есть
	CSup []string
	CReq []string
}

// CapConfig — потенциальная конфигурация a=pcfg:<num> t=<список> a=<альтернативы> (RFC 5939 §3.5.1).
// T — номера tcap (альтернативы); A — альтернативы набора атрибутов: "a=1|2" — [[1] [2]], "a=1,2" — [[1 2]]
type CapConfig struct {
	Num int
	T   []int
	A   [][]int
}

// CryptoLine — одна строка a=crypto:<tag> <suite> inline:<key>
type CryptoLine struct {
	Tag    int
	Suite  string // например AES_CM_128_HMAC_SHA1_80
	KeyB64 string // мастер-ключ и соль в base64, без lifetime и MKI
	// KeyParams — дописывается после ключа как есть: lifetime и MKI (RFC 4568 §6.1), например "|2^31" или
	// "|2^20|1:4"; пусто — только ключ. Только для своего offer (проверки разбора a=crypto в MM)
	KeyParams string
}

// Description — разобранный SDP
type Description struct {
	Media []Media
	// SessionCSup и SessionCReq — значения a=csup и a=creq уровня сессии (RFC 5939 §3.3), как есть
	SessionCSup []string
	SessionCReq []string
}

// Статические payload type (RFC 3551), для которых rtpmap можно не указывать
var staticCodecs = map[int]Codec{
	0:  {"PCMU", 8000, 1},
	3:  {"GSM", 8000, 1},
	4:  {"G723", 8000, 1},
	8:  {"PCMA", 8000, 1},
	9:  {"G722", 8000, 1}, // в SDP частота G.722 записывается как 8000
	18: {"G729", 8000, 1},
}

var directions = map[string]bool{"sendrecv": true, "sendonly": true, "recvonly": true, "inactive": true}

// Parse разбирает SDP. Незнакомые и некорректные строки пропускаются: нужные поля проверяются при использовании.
func Parse(text string) (*Description, error) {
	desc := &Description{}

	var (
		sessionAddr string
		sessionDir  string
		current     *Media
		mediaAddr   []string // c= внутри каждого раздела
		mediaDir    []string
	)

	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if len(line) < 2 || line[1] != '=' {
			continue
		}

		key, value := line[0], line[2:]

		switch key {
		case 'm':
			media, err := parseMediaLine(value)
			if err != nil {
				return nil, err
			}

			desc.Media = append(desc.Media, media)
			mediaAddr = append(mediaAddr, "")
			mediaDir = append(mediaDir, "")
			current = &desc.Media[len(desc.Media)-1]
		case 'c':
			addr := parseConnection(value)

			if current == nil {
				sessionAddr = addr
			} else {
				mediaAddr[len(mediaAddr)-1] = addr
			}
		case 'a':
			name, arg, _ := strings.Cut(value, ":")
			name = strings.TrimSpace(name)

			switch {
			case directions[name]:
				if current == nil {
					sessionDir = name
				} else {
					mediaDir[len(mediaDir)-1] = name
				}
			case name == "rtpmap" && current != nil:
				if pt, codec, ok := parseRtpmap(arg); ok {
					current.Codecs[pt] = codec
				}
			case name == "fmtp" && current != nil:
				ptText, params, ok := strings.Cut(strings.TrimSpace(arg), " ")
				if pt, err := strconv.Atoi(ptText); ok && err == nil {
					current.Fmtp[pt] = strings.TrimSpace(params)
				}
			case name == "rtcp" && current != nil:
				if fields := strings.Fields(arg); len(fields) > 0 {
					if n, err := strconv.Atoi(fields[0]); err == nil && n > 0 && n <= 65535 {
						current.RTCPPort = n
					}
				}
			case (name == "crypto" || name == "fingerprint" || name == "setup") && current != nil:
				current.applyCryptoAttr(name, arg)
			case (name == "tcap" || name == "acap" || name == "pcfg" || name == "acfg") && current != nil:
				current.applyCapAttr(name, arg)
			case name == "csup" && current == nil:
				desc.SessionCSup = append(desc.SessionCSup, arg)
			case name == "creq" && current == nil:
				desc.SessionCReq = append(desc.SessionCReq, arg)
			case name == "csup":
				current.CSup = append(current.CSup, arg)
			case name == "creq":
				current.CReq = append(current.CReq, arg)
			case name == "ptime" && current != nil:
				if n, err := strconv.Atoi(strings.TrimSpace(arg)); err == nil && n > 0 {
					current.PTime = n
				}
			}
		}
	}

	for i := range desc.Media {
		media := &desc.Media[i]

		media.Addr = mediaAddr[i]
		if media.Addr == "" {
			media.Addr = sessionAddr
		}

		media.Direction = mediaDir[i]
		if media.Direction == "" {
			media.Direction = sessionDir
		}

		if media.Direction == "" {
			media.Direction = "sendrecv"
		}

		for _, pt := range media.Payloads {
			if _, ok := media.Codecs[pt]; !ok {
				if codec, ok := staticCodecs[pt]; ok {
					media.Codecs[pt] = codec
				}
			}
		}
	}

	return desc, nil
}

// applyCryptoAttr учитывает a=crypto, a=fingerprint или a=setup (name — имя атрибута, arg — значение)
func (media *Media) applyCryptoAttr(name, arg string) {
	switch name {
	case "crypto":
		if line, ok := parseCrypto(arg); ok {
			media.Crypto = append(media.Crypto, line)
		}
	case "fingerprint":
		if fields := strings.Fields(arg); len(fields) >= 2 {
			media.FingerprintAlgo = fields[0]
			media.Fingerprint = fields[1]
		}
	case "setup":
		media.Setup = strings.TrimSpace(arg)
	}
}

// applyCapAttr учитывает атрибуты RFC 5939: a=tcap, a=acap, a=pcfg, a=acfg; некорректные пропускаются
func (media *Media) applyCapAttr(name, arg string) {
	arg = strings.TrimSpace(arg)

	switch name {
	case "tcap":
		fields := strings.Fields(arg)
		if len(fields) < 2 {
			return
		}

		if num, err := strconv.Atoi(fields[0]); err == nil && num > 0 {
			for i, proto := range fields[1:] {
				media.TCap[num+i] = proto
			}
		}
	case "acap":
		numText, attr, ok := strings.Cut(arg, " ")
		if num, err := strconv.Atoi(numText); ok && err == nil && num > 0 {
			media.ACap[num] = strings.TrimSpace(attr)
		}
	case "pcfg":
		if cfg, ok := parseCapConfig(arg); ok {
			media.PCfg = append(media.PCfg, cfg)
		}
	case "acfg":
		media.ACfg = append(media.ACfg, arg)
	}
}

// parseCapConfig разбирает "<num> [t=1,2] [a=1|2,3]". Квадратные скобки (необязательные атрибуты) и минус
// (удаление атрибута) тестеру не нужны: снимаются, номера учитываются как есть; прочие параметры пропускаются
func parseCapConfig(arg string) (CapConfig, bool) {
	fields := strings.Fields(arg)
	if len(fields) == 0 {
		return CapConfig{}, false
	}

	num, err := strconv.Atoi(fields[0])
	if err != nil || num < 1 {
		return CapConfig{}, false
	}

	cfg := CapConfig{Num: num}
	clean := strings.NewReplacer("[", "", "]", "", "-", "")

	for _, field := range fields[1:] {
		key, value, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}

		value = clean.Replace(value)

		switch key {
		case "t":
			for _, alt := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == '|' }) {
				if n, err := strconv.Atoi(alt); err == nil {
					cfg.T = append(cfg.T, n)
				}
			}
		case "a":
			for _, alt := range strings.Split(value, "|") {
				var set []int

				for _, item := range strings.Split(alt, ",") {
					if n, err := strconv.Atoi(item); err == nil {
						set = append(set, n)
					}
				}

				if len(set) > 0 {
					cfg.A = append(cfg.A, set)
				}
			}
		}
	}

	return cfg, true
}

// WithCapConfig возвращает копию секции, в которой выбрана потенциальная конфигурация RFC 5939: профиль m-строки —
// из a=tcap номер t (0 — профиль не меняется), крипто-атрибуты (a=crypto, a=fingerprint, a=setup) — из a=acap с
// номерами acaps вместо атрибутов самой секции. Ошибка — номера нет в секции
func (media Media) WithCapConfig(t int, acaps []int) (Media, error) {
	derived := media
	derived.Crypto = nil
	derived.FingerprintAlgo, derived.Fingerprint, derived.Setup = "", "", ""

	if t != 0 {
		proto, ok := media.TCap[t]
		if !ok {
			return Media{}, fmt.Errorf("sdp: нет a=tcap с номером %d", t)
		}

		derived.Proto = proto
	}

	for _, num := range acaps {
		attr, ok := media.ACap[num]
		if !ok {
			return Media{}, fmt.Errorf("sdp: нет a=acap с номером %d", num)
		}

		name, arg, _ := strings.Cut(attr, ":")
		derived.applyCryptoAttr(strings.TrimSpace(name), arg)
	}

	return derived, nil
}

// parseMediaLine разбирает "audio 12352 RTP/AVP 0 8"
func parseMediaLine(value string) (Media, error) {
	fields := strings.Fields(value)
	if len(fields) < 3 {
		return Media{}, fmt.Errorf("sdp: неверная строка m=%s", value)
	}

	// порт может быть записан как "12352/2" (число портов)
	portText, _, _ := strings.Cut(fields[1], "/")

	port, err := strconv.Atoi(portText)
	if err != nil || port < 0 || port > 65535 {
		return Media{}, fmt.Errorf("sdp: неверный порт в строке m=%s", value)
	}

	media := Media{
		Type:   fields[0],
		Port:   port,
		Proto:  fields[2],
		Codecs: map[int]Codec{},
		Fmtp:   map[int]string{},
		TCap:   map[int]string{},
		ACap:   map[int]string{},
	}

	for _, format := range fields[3:] {
		if pt, err := strconv.Atoi(format); err == nil {
			media.Payloads = append(media.Payloads, pt)
		}
	}

	return media, nil
}

// parseConnection достаёт адрес из "IN IP4 1.2.3.4" (с необязательным "/ttl")
func parseConnection(value string) string {
	fields := strings.Fields(value)
	if len(fields) < 3 {
		return ""
	}

	addr, _, _ := strings.Cut(fields[2], "/")

	return addr
}

// parseCrypto разбирает "1 AES_CM_128_HMAC_SHA1_80 inline:<b64>[|lifetime][|MKI:len][ параметры сеанса]".
// Ключ — текст после "inline:" до первого '|' или пробела; строки без тега, suite или inline: пропускаются.
func parseCrypto(arg string) (CryptoLine, bool) {
	fields := strings.Fields(arg)
	if len(fields) < 3 {
		return CryptoLine{}, false
	}

	tag, err := strconv.Atoi(fields[0])
	if err != nil || tag < 0 {
		return CryptoLine{}, false
	}

	params, ok := strings.CutPrefix(fields[2], "inline:")
	if !ok {
		return CryptoLine{}, false
	}

	key, _, _ := strings.Cut(params, "|")
	if key == "" {
		return CryptoLine{}, false
	}

	return CryptoLine{Tag: tag, Suite: fields[1], KeyB64: key}, true
}

// parseRtpmap разбирает "0 PCMU/8000" и "111 opus/48000/2"
func parseRtpmap(arg string) (int, Codec, bool) {
	ptText, rest, ok := strings.Cut(strings.TrimSpace(arg), " ")
	if !ok {
		return 0, Codec{}, false
	}

	pt, err := strconv.Atoi(ptText)
	if err != nil {
		return 0, Codec{}, false
	}

	parts := strings.Split(strings.TrimSpace(rest), "/")

	codec := Codec{Name: parts[0], Channels: 1}
	if len(parts) < 2 {
		return 0, Codec{}, false
	}

	rate, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, Codec{}, false
	}

	codec.ClockRate = rate

	if len(parts) > 2 {
		if ch, err := strconv.Atoi(parts[2]); err == nil && ch > 0 {
			codec.Channels = ch
		}
	}

	return pt, codec, true
}

// Audio возвращает первый раздел audio
func (desc *Description) Audio() (*Media, error) {
	return desc.firstOf("audio")
}

// Video возвращает первый раздел video
func (desc *Description) Video() (*Media, error) {
	return desc.firstOf("video")
}

func (desc *Description) firstOf(mediaType string) (*Media, error) {
	for i := range desc.Media {
		if desc.Media[i].Type == mediaType {
			return &desc.Media[i], nil
		}
	}

	return nil, fmt.Errorf("sdp: нет раздела m=%s", mediaType)
}

// PayloadCodec — кодек вместе с номером payload type для SDP
type PayloadCodec struct {
	PayloadType int
	Codec
	Fmtp string // параметры для a=fmtp (например "0-15" у telephone-event); пусто — строки нет
}

// Профили m-строки (транспорт), которые тестер умеет ставить в свой SDP
const (
	TransportAVP     = "RTP/AVP"
	TransportSAVP    = "RTP/SAVP"
	TransportTLSSAVP = "UDP/TLS/RTP/SAVP"
)

// Transports — допустимые значения Offer.Transport (варианты с F — для проверки отказа MM)
var Transports = []string{TransportAVP, TransportSAVP, TransportTLSSAVP, "RTP/AVPF", "RTP/SAVPF", "UDP/TLS/RTP/SAVPF"}

// ValidTransport — профиль m-строки из списка Transports (регистр важен: SDP его не меняет)
func ValidTransport(transport string) bool {
	for _, t := range Transports {
		if t == transport {
			return true
		}
	}

	return false
}

// IsAVP — открытый профиль RTP/AVP или RTP/AVPF: в нём a=crypto и a=fingerprint — «best-effort SRTP»,
// и ответ без них означает открытый RTP на том же порту
func IsAVP(transport string) bool {
	return strings.EqualFold(transport, TransportAVP) || strings.EqualFold(transport, "RTP/AVPF")
}

// Offer — параметры аудио-SDP, которое собирает тестер (и offer, и answer на offer удалённой стороны)
type Offer struct {
	IP     string
	Port   int
	Codecs []PayloadCodec
	PTime  int
	// Version — версия сеанса в o= (у re-INVITE она больше, чем у первого offer); 0 по умолчанию
	Version int
	// Transport — профиль m-строки; пусто — RTP/AVP
	Transport string
	// Crypto — строки a=crypto для SDES (в порядке вывода)
	Crypto []CryptoLine
	// CryptoFirst — значения a=crypto (после "a=crypto:"), печатаемые как есть перед Crypto: строки, которые
	// MM должен пропустить (RFC 4568 §5.1.2)
	CryptoFirst []string
	// FingerprintAlgo и Fingerprint — a=fingerprint:<algo> <hex> для DTLS-SRTP (RFC 8122); пусто — строки нет.
	// Setup — a=setup:<роль> (actpass, active, passive); пусто — строки нет. Печатается и без fingerprint:
	// так тестер собирает заведомо неверный DTLS-ответ
	FingerprintAlgo string
	Fingerprint     string
	Setup           string
	// ACfg — значения a=acfg (RFC 5939: выбранная потенциальная конфигурация в ответе), по строке на каждое
	ACfg []string
	// CapTransport — offer RFC 5939: не пусто — Crypto/Fingerprint/Setup уходят не в основную конфигурацию,
	// а в a=acap, профиль SRTP — в a=tcap:1 <CapTransport>, a=pcfg:1 t=1 a=... (основная конфигурация — Transport)
	CapTransport string
	// SessionCReq и CReq — значения a=creq (RFC 5939 §3.3.2) уровня сессии и аудио, по строке на каждое, как есть
	SessionCReq []string
	CReq        []string
	// DTLSSessionLevel — a=fingerprint и a=setup на уровне сессии (до m=), а не в аудио (RFC 8122 §5, RFC 4145 §4);
	// в offer RFC 5939 они тогда не уходят в a=acap: a=pcfg:1 t=1 — как в примере RFC 5763 §7.1
	DTLSSessionLevel bool
	// ACapSessionLevel — a=acap offer RFC 5939 на уровне сессии, a=pcfg аудио ссылается на них (RFC 5939 §3.4.1)
	ACapSessionLevel bool
}

// String собирает SDP в формате с CRLF
func (offer Offer) String() string {
	var b strings.Builder

	payloads := make([]string, len(offer.Codecs))
	for i, c := range offer.Codecs {
		payloads[i] = strconv.Itoa(c.PayloadType)
	}

	fmt.Fprintf(&b, "v=0\r\n")
	fmt.Fprintf(&b, "o=tester 0 %d IN IP4 %s\r\n", offer.Version, offer.IP)
	fmt.Fprintf(&b, "s=-\r\n")
	fmt.Fprintf(&b, "c=IN IP4 %s\r\n", offer.IP)
	fmt.Fprintf(&b, "t=0 0\r\n")

	for _, creq := range offer.SessionCReq {
		fmt.Fprintf(&b, "a=creq:%s\r\n", creq)
	}

	if offer.DTLSSessionLevel {
		offer.writeDTLS(&b)
	}

	if offer.CapTransport != "" && offer.ACapSessionLevel {
		attrs, _ := offer.capAttrs()
		writeACaps(&b, attrs)
	}

	transport := offer.Transport
	if transport == "" {
		transport = TransportAVP
	}

	fmt.Fprintf(&b, "m=audio %d %s %s\r\n", offer.Port, transport, strings.Join(payloads, " "))

	for _, c := range offer.Codecs {
		if c.Channels > 1 {
			fmt.Fprintf(&b, "a=rtpmap:%d %s/%d/%d\r\n", c.PayloadType, c.Name, c.ClockRate, c.Channels)
		} else {
			fmt.Fprintf(&b, "a=rtpmap:%d %s/%d\r\n", c.PayloadType, c.Name, c.ClockRate)
		}

		if c.Fmtp != "" {
			fmt.Fprintf(&b, "a=fmtp:%d %s\r\n", c.PayloadType, c.Fmtp)
		}
	}

	if offer.PTime > 0 {
		fmt.Fprintf(&b, "a=ptime:%d\r\n", offer.PTime)
	}

	for _, cfg := range offer.ACfg {
		fmt.Fprintf(&b, "a=acfg:%s\r\n", cfg)
	}

	for _, creq := range offer.CReq {
		fmt.Fprintf(&b, "a=creq:%s\r\n", creq)
	}

	if offer.CapTransport != "" {
		offer.writeCapNeg(&b)
	} else {
		offer.writeCrypto(&b)
	}

	fmt.Fprintf(&b, "a=sendrecv\r\n")

	return b.String()
}

// writeCrypto печатает a=crypto, a=fingerprint и a=setup основной конфигурации
func (offer Offer) writeCrypto(b *strings.Builder) {
	for _, v := range offer.CryptoFirst {
		fmt.Fprintf(b, "a=crypto:%s\r\n", v)
	}

	for _, c := range offer.Crypto {
		fmt.Fprintf(b, "a=crypto:%d %s inline:%s%s\r\n", c.Tag, c.Suite, c.KeyB64, c.KeyParams)
	}

	if !offer.DTLSSessionLevel {
		offer.writeDTLS(b)
	}
}

// writeDTLS печатает a=fingerprint и a=setup (в аудио или на уровне сессии — решает вызывающий)
func (offer Offer) writeDTLS(b *strings.Builder) {
	if offer.Fingerprint != "" {
		fmt.Fprintf(b, "a=fingerprint:%s %s\r\n", offer.FingerprintAlgo, offer.Fingerprint)
	}

	if offer.Setup != "" {
		fmt.Fprintf(b, "a=setup:%s\r\n", offer.Setup)
	}
}

// capAttrs — значения a=acap offer RFC 5939 (по порядку номеров с 1) и разделитель номеров в a=pcfg:
// "|" — альтернативы ключей SDES, "," — fingerprint и setup DTLS вместе
func (offer Offer) capAttrs() ([]string, string) {
	var (
		attrs []string
		sep   = "|"
	)

	for _, c := range offer.Crypto {
		attrs = append(attrs, fmt.Sprintf("crypto:%d %s inline:%s%s", c.Tag, c.Suite, c.KeyB64, c.KeyParams))
	}

	if !offer.DTLSSessionLevel && (offer.Fingerprint != "" || offer.Setup != "") {
		sep = ","

		if offer.Fingerprint != "" {
			attrs = append(attrs, fmt.Sprintf("fingerprint:%s %s", offer.FingerprintAlgo, offer.Fingerprint))
		}

		if offer.Setup != "" {
			attrs = append(attrs, "setup:"+offer.Setup)
		}
	}

	return attrs, sep
}

// writeACaps печатает a=acap:<i> <значение> с номерами с 1
func writeACaps(b *strings.Builder, attrs []string) {
	for i, attr := range attrs {
		fmt.Fprintf(b, "a=acap:%d %s\r\n", i+1, attr)
	}
}

// writeCapNeg печатает offer RFC 5939: a=tcap:1 <CapTransport>, крипто — в a=acap:1..N, одна a=pcfg:1 t=1:
// SDES — альтернативы a=1|2|..., DTLS — a=fingerprint и a=setup вместе (a=1,2)
func (offer Offer) writeCapNeg(b *strings.Builder) {
	attrs, sep := offer.capAttrs()

	fmt.Fprintf(b, "a=tcap:1 %s\r\n", offer.CapTransport)

	if !offer.ACapSessionLevel {
		writeACaps(b, attrs)
	}

	nums := make([]string, len(attrs))
	for i := range attrs {
		nums[i] = strconv.Itoa(i + 1)
	}

	if len(nums) > 0 {
		fmt.Fprintf(b, "a=pcfg:1 t=1 a=%s\r\n", strings.Join(nums, sep))
	} else {
		fmt.Fprintf(b, "a=pcfg:1 t=1\r\n")
	}
}

// VideoSection — раздел m=video, который тестер добавляет к своему SDP
type VideoSection struct {
	Port      int
	Codec     PayloadCodec
	RTCPFbPLI bool   // добавить a=rtcp-fb:* nack pli
	Direction string // пусто — sendrecv
}

// String собирает раздел m=video в формате с CRLF (без сессионной части)
func (section VideoSection) String() string {
	var b strings.Builder

	c := section.Codec

	fmt.Fprintf(&b, "m=video %d RTP/AVP %d\r\n", section.Port, c.PayloadType)
	fmt.Fprintf(&b, "a=rtpmap:%d %s/%d\r\n", c.PayloadType, c.Name, c.ClockRate)

	if c.Fmtp != "" {
		fmt.Fprintf(&b, "a=fmtp:%d %s\r\n", c.PayloadType, c.Fmtp)
	}

	if section.RTCPFbPLI {
		fmt.Fprintf(&b, "a=rtcp-fb:* nack pli\r\n")
	}

	direction := section.Direction
	if direction == "" {
		direction = "sendrecv"
	}

	fmt.Fprintf(&b, "a=%s\r\n", direction)

	return b.String()
}

// AppendSection добавляет раздел m= в конец SDP; концы строк приводятся к CRLF
func AppendSection(base, section string) string {
	base = strings.TrimRight(strings.ReplaceAll(base, "\r\n", "\n"), "\n")
	base = strings.ReplaceAll(base, "\n", "\r\n")

	return base + "\r\n" + section
}
