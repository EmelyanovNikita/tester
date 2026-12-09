package scenario

import (
	"encoding/json"
	"fmt"
	"math"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"tester_mm/internal/rtp"
	"tester_mm/internal/sdp"
)

// RTPOption — именованный аргумент RTP-команды: tone = 440
type RTPOption struct {
	Name  string
	Value string // выражение сценария, вычисляется при выполнении
}

// rtpSpec описывает допустимые аргументы RTP-команды
type rtpSpec struct {
	minArgs, maxArgs int
	options          []string
	usage            string
}

var rtpSpecs = map[string]rtpSpec{
	"rtp_open": {
		minArgs: 0, maxArgs: 1,
		options: []string{"ip", "port", "codecs", "ptime", "dtmf_pt", "srtp", "dtls_setup", "offer", "transport", "answer_mangle", "capneg", "creq", "session_creq", "crypto_key_params", "crypto_first", "dtls_session_level", "acap_session_level"},
		usage:   "rtp = rtp_open(srtp = \"sdes\", capneg = true, creq = \"cap-v0\", session_creq = \"cap-v0\")  или  rtp = rtp_open()  или  rtp = rtp_open(sdp_offer)  или  rtp = rtp_open(codecs = \"PCMA,telephone-event\", ptime = 20, srtp = \"sdes\" | \"dtls\", dtls_setup = \"actpass\", transport = \"RTP/SAVP\")  или  rtp = rtp_open(srtp = \"sdes\" | \"dtls\", offer = offer_2, answer_mangle = \"crypto_two\" | \"acfg_wrong_cfg\" | ...)",
	},
	"rtp_start": {
		minArgs: 2, maxArgs: 2,
		options: []string{"host", "tone", "file", "record", "send"},
		usage:   "rtp_start(rtp, chan.sdp_answer, tone = 440, record = \"in_{instance}.wav\")  или  rtp_start(rtp, chan.sdp_answer, file = \"speech.wav\")",
	},
	"rtp_dtmf": {
		minArgs: 2, maxArgs: 2,
		options: []string{"duration", "gap", "volume"},
		usage:   "rtp_dtmf(rtp, \"123#\", duration = 160, gap = 100, volume = 10)",
	},
	"rtp_stats": {minArgs: 1, maxArgs: 1, usage: "st = rtp_stats(rtp)"},
	"sdp_info":  {minArgs: 1, maxArgs: 1, usage: "info = sdp_info(answer_1)"},
	"rtp_stop":  {minArgs: 1, maxArgs: 1, usage: "st = rtp_stop(rtp)"},

	// Видео (videocmd.go)
	"video_open": {
		minArgs: 0, maxArgs: 1,
		options: []string{"ip", "codec", "pt", "offer"},
		usage:   "v = video_open(rtp_a)  или  v = video_open(rtp_b, offer = offer_2)  или  v = video_open(codec = \"VP8\")",
	},
	"video_start": {
		minArgs: 2, maxArgs: 2,
		options: []string{"host", "file", "fps", "drop_keyframes"},
		usage:   "video_start(v, chan.sdp_answer)  или  video_start(v, offer_2, file = \"video.h264\", fps = 25)",
	},
	"video_pli": {
		minArgs: 1, maxArgs: 1,
		options: []string{"count", "interval"},
		usage:   "video_pli(v)  или  video_pli(v, count = 3, interval = 100)",
	},
	"video_stats": {minArgs: 1, maxArgs: 1, usage: "st = video_stats(v)"},
	"video_stop":  {minArgs: 1, maxArgs: 1, usage: "st = video_stop(v)"},
}

// rtpMustAssign — команды, результат которых обязательно сохранять в переменную
var rtpMustAssign = map[string]bool{"rtp_open": true, "video_open": true, "sdp_info": true}

// rtpNoValue — команды, которые ничего не возвращают
var rtpNoValue = map[string]bool{"rtp_start": true, "rtp_dtmf": true, "video_start": true, "video_pli": true}

var rtpCallRe = regexp.MustCompile(`^([a-z_]+)\s*\((.*)\)$`)

var optionNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// rtpKeyword возвращает имя RTP-команды, с которой начинается строка, или ""
func rtpKeyword(line string) string {
	for name := range rtpSpecs {
		// без скобки это не вызов, а переменная с похожим именем: rtp_stop = rtp_open
		if startsWithKeyword(line, name) && strings.HasPrefix(strings.TrimSpace(line[len(name):]), "(") {
			return name
		}
	}

	return ""
}

// parseRTP разбирает вызов RTP-команды; expr — вся конструкция, начиная с имени команды
func (parser *Parser) parseRTP(expr, name string, lineNum int) (Command, error) {
	spec := rtpSpecs[name]
	syntax := fmt.Errorf("строка %d: неверный синтаксис %s, ожидается: %s", lineNum, name, spec.usage)

	m := rtpCallRe.FindStringSubmatch(expr)
	if m == nil || m[1] != name {
		return Command{}, syntax
	}

	cmd := Command{IsRTP: true, RTPOp: name}

	if strings.TrimSpace(m[2]) != "" {
		for _, arg := range splitArgs(m[2]) {
			arg = strings.TrimSpace(arg)
			if arg == "" {
				return Command{}, fmt.Errorf("строка %d: %s: пустой аргумент", lineNum, name)
			}

			optName, optValue, isOption, err := splitOption(arg)
			if err != nil {
				return Command{}, fmt.Errorf("строка %d: %s: %v", lineNum, name, err)
			}

			if !isOption {
				cmd.RTPArgs = append(cmd.RTPArgs, arg)
				continue
			}

			if !contains(spec.options, optName) {
				allowed := "именованных аргументов нет"
				if len(spec.options) > 0 {
					allowed = "допустимы: " + strings.Join(spec.options, ", ")
				}

				return Command{}, fmt.Errorf("строка %d: %s: неизвестный параметр %q (%s)", lineNum, name, optName, allowed)
			}

			for _, existing := range cmd.RTPOpts {
				if existing.Name == optName {
					return Command{}, fmt.Errorf("строка %d: %s: параметр %q указан дважды", lineNum, name, optName)
				}
			}

			cmd.RTPOpts = append(cmd.RTPOpts, RTPOption{Name: optName, Value: optValue})
		}
	}

	if len(cmd.RTPArgs) < spec.minArgs || len(cmd.RTPArgs) > spec.maxArgs {
		return Command{}, syntax
	}

	return cmd, nil
}

// splitOption делит "имя = значение". Значение без имени — позиционный аргумент.
// Знак = внутри кавычек не считается; сравнения (==, !=, <=, >=) в аргументах RTP-команд не поддерживаются.
func splitOption(arg string) (name, value string, isOption bool, err error) {
	inQuotes := false

	for i := 0; i < len(arg); i++ {
		ch := arg[i]

		if ch == '"' {
			inQuotes = !inQuotes
			continue
		}

		if inQuotes || ch != '=' {
			continue
		}

		if (i+1 < len(arg) && arg[i+1] == '=') || (i > 0 && strings.IndexByte("!<>", arg[i-1]) >= 0) {
			return "", "", false, fmt.Errorf("сравнение в аргументе %q не поддерживается", arg)
		}

		name = strings.TrimSpace(arg[:i])
		value = strings.TrimSpace(arg[i+1:])

		if !optionNameRe.MatchString(name) {
			return "", "", false, fmt.Errorf("слева от = должно быть имя параметра, получено %q", name)
		}

		if value == "" {
			return "", "", false, fmt.Errorf("у параметра %q нет значения", name)
		}

		return name, value, true, nil
	}

	return "", "", false, nil
}

func contains(list []string, item string) bool {
	for _, s := range list {
		if s == item {
			return true
		}
	}

	return false
}

// ===== Выполнение =====

// SetRTP задаёт фабрику RTP-сеансов; без неё rtp_open недоступен
func (executor *Executor) SetRTP(factory *rtp.Factory) {
	executor.rtpFactory = factory
}

// runRTP выполняет rtp_open / rtp_start / rtp_dtmf / rtp_stats / rtp_stop и видео-команды video_*
func (executor *Executor) runRTP(label string, cmd Command) error {
	if executor.rtpFactory == nil {
		return fmt.Errorf("%s: RTP не настроен", cmd.RTPOp)
	}

	options, err := executor.rtpOptions(cmd)
	if err != nil {
		return fmt.Errorf("%s: %w", cmd.RTPOp, err)
	}

	switch cmd.RTPOp {
	case "rtp_open":
		return executor.rtpOpen(label, cmd, options)
	case "rtp_start":
		return executor.rtpStart(label, cmd, options)
	case "rtp_dtmf":
		return executor.rtpDTMF(label, cmd, options)
	case "sdp_info":
		return executor.sdpInfo(label, cmd)
	case "video_open":
		return executor.videoOpen(label, cmd, options)
	case "video_start":
		return executor.videoStart(label, cmd, options)
	case "video_pli":
		return executor.videoPLI(label, cmd, options)
	case "video_stats", "video_stop":
		return executor.videoFinish(label, cmd)
	default:
		return executor.rtpFinish(label, cmd)
	}
}

// rtpOptions вычисляет значения именованных аргументов
func (executor *Executor) rtpOptions(cmd Command) (map[string]string, error) {
	options := make(map[string]string, len(cmd.RTPOpts))

	for _, opt := range cmd.RTPOpts {
		value, err := executor.exprParser.ResolveValue(opt.Value)
		if err != nil {
			return nil, fmt.Errorf("параметр %s: %w", opt.Name, err)
		}

		options[opt.Name] = value
	}

	return options, nil
}

func (executor *Executor) rtpOpen(label string, cmd Command, options map[string]string) error {
	var opts rtp.OpenOptions

	if len(cmd.RTPArgs) == 1 {
		if len(options) > 0 {
			return fmt.Errorf("rtp_open: готовый SDP нельзя сочетать с параметрами (%s)", strings.Join(sortedKeys(options), ", "))
		}

		offer, err := executor.exprParser.ResolveValue(cmd.RTPArgs[0])
		if err != nil {
			return fmt.Errorf("rtp_open: SDP: %w", err)
		}

		desc, err := sdp.Parse(offer)
		if err != nil {
			return fmt.Errorf("rtp_open: %w", err)
		}

		audio, err := desc.Audio()
		if err != nil {
			return fmt.Errorf("rtp_open: %w", err)
		}

		if audio.Port == 0 {
			return fmt.Errorf("rtp_open: в SDP порт 0")
		}

		opts = rtp.OpenOptions{IP: audio.Addr, Port: audio.Port, Offer: offer, PTime: audio.PTime}
	} else {
		var err error

		if opts, err = openOptionsFrom(options); err != nil {
			return fmt.Errorf("rtp_open: %w", err)
		}
	}

	session, err := executor.rtpFactory.Open(opts)
	if err != nil {
		return fmt.Errorf("rtp_open: %w", err)
	}

	if executor.rtpSessions == nil {
		executor.rtpSessions = map[string]*rtp.Session{}
	}

	executor.rtpSessions[session.ID()] = session

	fields := map[string]interface{}{
		"id":        session.ID(),
		"ip":        session.IP(),
		"port":      session.Port(),
		"sdp":       session.Offer(),
		"sdp_plain": session.PlainOffer(),
	}

	for name, value := range answerFields(opts.AnswerTo, session.Offer()) {
		fields[name] = value
	}

	handle, _ := json.Marshal(fields)

	executor.tracef("[%s] rtp_open: сеанс %s, UDP %s:%d%s", label, session.ID(), session.IP(), session.Port(), openNote(opts, session))

	if cmd.VarName != "" {
		executor.exprParser.vars.Set(cmd.VarName, string(handle))
		executor.tracef("[%s] сеанс сохранён в переменную '%s' (поля %s)", label, cmd.VarName, strings.Join(sortedFieldNames(fields), ", "))
	}

	return nil
}

// sdpInfo разбирает SDP (например sdp_answer MM) в поля для проверок сценария: proto, crypto (число a=crypto аудио),
// fingerprint (1 — есть), acfg, csup, creq (значения аудио через "; ") и их число (acfg_count, csup_count, creq_count),
// session_csup, session_creq и session_csup_count, session_creq_count — то же на уровне сессии (RFC 5939 §3.3)
func (executor *Executor) sdpInfo(label string, cmd Command) error {
	text, err := executor.exprParser.ResolveValue(cmd.RTPArgs[0])
	if err != nil {
		return fmt.Errorf("sdp_info: SDP: %w", err)
	}

	desc, err := sdp.Parse(text)
	if err != nil {
		return fmt.Errorf("sdp_info: %w", err)
	}

	audio, err := desc.Audio()
	if err != nil {
		return fmt.Errorf("sdp_info: %w", err)
	}

	fingerprint := 0
	if audio.Fingerprint != "" {
		fingerprint = 1
	}

	fields := map[string]interface{}{
		"proto":              audio.Proto,
		"crypto":             len(audio.Crypto),
		"fingerprint":        fingerprint,
		"acfg":               strings.Join(audio.ACfg, "; "),
		"acfg_count":         len(audio.ACfg),
		"csup":               strings.Join(audio.CSup, "; "),
		"csup_count":         len(audio.CSup),
		"creq":               strings.Join(audio.CReq, "; "),
		"creq_count":         len(audio.CReq),
		"session_csup":       strings.Join(desc.SessionCSup, "; "),
		"session_csup_count": len(desc.SessionCSup),
		"session_creq":       strings.Join(desc.SessionCReq, "; "),
		"session_creq_count": len(desc.SessionCReq),
	}

	handle, _ := json.Marshal(fields)

	executor.tracef("[%s] sdp_info: %s", label, string(handle))

	if cmd.VarName != "" {
		executor.exprParser.vars.Set(cmd.VarName, string(handle))
	}

	return nil
}

// answerFields — поля описателя сеанса, отвечающего на offer (для проверок offer MM в сценарии):
// offer_proto — профиль m-строки аудио offer; offer_crypto — число a=crypto, a=fingerprint и a=setup в аудио-секции
// offer вне a=acap; offer_pcfg, offer_tcap, offer_acap — число a=pcfg, профилей a=tcap и a=acap (RFC 5939);
// acfg — a=acfg своего ответа (через "; ", пусто — строки нет). Без offer — пусто
func answerFields(offer, own string) map[string]interface{} {
	if offer == "" {
		return nil
	}

	fields := map[string]interface{}{"offer_proto": "", "offer_crypto": 0, "offer_pcfg": 0, "offer_tcap": 0, "offer_acap": 0, "acfg": ""}

	if desc, err := sdp.Parse(offer); err == nil {
		if audio, err := desc.Audio(); err == nil {
			crypto := len(audio.Crypto)

			if audio.Fingerprint != "" {
				crypto++
			}

			if audio.Setup != "" {
				crypto++
			}

			fields["offer_proto"] = audio.Proto
			fields["offer_crypto"] = crypto
			fields["offer_pcfg"] = len(audio.PCfg)
			fields["offer_tcap"] = len(audio.TCap)
			fields["offer_acap"] = len(audio.ACap)
		}
	}

	if desc, err := sdp.Parse(own); err == nil {
		if audio, err := desc.Audio(); err == nil {
			fields["acfg"] = strings.Join(audio.ACfg, "; ")
		}
	}

	return fields
}

// sortedFieldNames — имена полей описателя по алфавиту (для лога)
func sortedFieldNames(fields map[string]interface{}) []string {
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}

	sort.Strings(names)

	return names
}

// openNote описывает SDP сеанса для строки лога rtp_open: профиль m-строки, SRTP, ответ на offer и порчу ответа
func openNote(opts rtp.OpenOptions, session *rtp.Session) string {
	if opts.Offer != "" {
		return ""
	}

	note := ", " + session.Transport()

	switch opts.SRTP {
	case rtp.SRTPModeSDES:
		note += ", SRTP sdes " + rtp.SRTPSuite
	case rtp.SRTPModeDTLS:
		note += ", SRTP dtls " + rtp.SRTPSuite + ", a=setup:" + dtlsSetupOf(session.Offer())
	}

	if opts.AnswerTo != "" {
		switch opts.SRTP {
		case rtp.SRTPModeSDES:
			note += " (ответ на offer: тег из offer, свой ключ)"
		case rtp.SRTPModeDTLS:
			note += " (ответ на offer: свой fingerprint)"
		default:
			note += " (ответ на offer без шифрования)"
		}
	}

	if desc, err := sdp.Parse(session.Offer()); err == nil {
		if audio, err := desc.Audio(); err == nil && len(audio.ACfg) > 0 {
			note += ", RFC 5939 a=acfg:" + strings.Join(audio.ACfg, "; a=acfg:")
		}
	}

	if opts.AnswerMangle != "" {
		note += ", ответ НАМЕРЕННО испорчен: " + opts.AnswerMangle
	}

	return note
}

// dtlsSetupOf достаёт a=setup из своего SDP ("нет", если строки нет)
func dtlsSetupOf(text string) string {
	desc, err := sdp.Parse(text)
	if err != nil {
		return "нет"
	}

	audio, err := desc.Audio()
	if err != nil || audio.Setup == "" {
		return "нет"
	}

	return audio.Setup
}

func openOptionsFrom(options map[string]string) (rtp.OpenOptions, error) {
	opts := rtp.OpenOptions{IP: options["ip"]}

	if v, ok := options["port"]; ok {
		port, err := strconv.Atoi(v)
		if err != nil || port < 1 || port > 65535 {
			return opts, fmt.Errorf("port: ожидается число 1-65535, получено %q", v)
		}

		opts.Port = port
	}

	if v, ok := options["ptime"]; ok {
		ptime, err := strconv.Atoi(v)
		if err != nil {
			return opts, fmt.Errorf("ptime: ожидается число миллисекунд, получено %q", v)
		}

		opts.PTime = ptime
	}

	if v, ok := options["dtmf_pt"]; ok {
		pt, err := strconv.Atoi(v)
		if err != nil || pt < 96 || pt > 127 {
			return opts, fmt.Errorf("dtmf_pt: ожидается динамический payload type 96-127, получено %q", v)
		}

		opts.DTMFPT = pt
	}

	if v, ok := options["srtp"]; ok {
		// sdes: свой ключ уходит в offer строкой a=crypto, ключ удалённой стороны берётся из её SDP в rtp_start;
		// dtls: в offer a=fingerprint и a=setup, ключи выводятся из DTLS-хэндшейка после rtp_start
		if v != rtp.SRTPModeSDES && v != rtp.SRTPModeDTLS {
			return opts, fmt.Errorf("srtp: поддерживаются %q (SDES) и %q (DTLS-SRTP), оба %s, получено %q",
				rtp.SRTPModeSDES, rtp.SRTPModeDTLS, rtp.SRTPSuite, v)
		}

		opts.SRTP = v
	}

	if v, ok := options["offer"]; ok {
		// offer удалённой стороны (например, sdp_offer от MM): тестер на него отвечает. Профиль m-строки — из offer;
		// sdes — a=crypto с тегом строки AES_CM_128_HMAC_SHA1_80 из offer и своим ключом;
		// dtls — свой a=fingerprint и a=setup (по умолчанию active); без srtp — ответ без шифрования.
		// Offer RFC 5939 (a=pcfg) при srtp: выбирается потенциальная конфигурация SRTP, в ответе её профиль из a=tcap,
		// a=acfg и крипто по a=acap; без srtp — ответ RTP/AVP без a=acfg (основная конфигурация, открытый RTP)
		if v == "" {
			return opts, fmt.Errorf("offer: пустой SDP")
		}

		opts.AnswerTo = v
	}

	if v, ok := options["transport"]; ok {
		if !sdp.ValidTransport(v) {
			return opts, fmt.Errorf("transport: %q, допустимо: %s", v, strings.Join(sdp.Transports, ", "))
		}

		opts.Transport = v
	}

	if v, ok := options["answer_mangle"]; ok {
		if opts.AnswerTo == "" {
			return opts, fmt.Errorf("answer_mangle задаётся только вместе с offer (портится ответ на offer)")
		}

		if !contains(rtp.Mangles, v) {
			return opts, fmt.Errorf("answer_mangle: %q, допустимо: %s", v, strings.Join(rtp.Mangles, ", "))
		}

		opts.AnswerMangle = v
	}

	if v, ok := options["capneg"]; ok {
		switch v {
		case "true":
			opts.CapNeg = true
		case "false":
		default:
			return opts, fmt.Errorf("capneg: ожидается true или false, получено %q", v)
		}
	}

	// a=creq как есть, в том числе пустое значение и мусор (негативные проверки MM)
	if v, ok := options["creq"]; ok {
		opts.CReq = []string{v}
	}

	if v, ok := options["session_creq"]; ok {
		opts.SessionCReq = []string{v}
	}

	// lifetime/MKI после своего ключа и лишняя строка a=crypto перед своей — проверки разбора a=crypto в MM
	if v, ok := options["crypto_key_params"]; ok {
		opts.CryptoKeyParams = v
	}

	if v, ok := options["crypto_first"]; ok {
		opts.CryptoFirst = []string{v}
	}

	// fingerprint/setup и a=acap на уровне сессии своего SDP (RFC 8122 §5, RFC 4145 §4, RFC 5939 §3.4.1)
	for _, name := range []string{"dtls_session_level", "acap_session_level"} {
		v, ok := options[name]
		if !ok {
			continue
		}

		if v != "true" && v != "false" {
			return opts, fmt.Errorf("%s: ожидается true или false, получено %q", name, v)
		}

		if name == "dtls_session_level" {
			opts.DTLSSessionLevel = v == "true"
		} else {
			opts.ACapSessionLevel = v == "true"
		}
	}

	if v, ok := options["dtls_setup"]; ok {
		if opts.SRTP != rtp.SRTPModeDTLS {
			return opts, fmt.Errorf("dtls_setup задаётся только вместе с srtp = %q", rtp.SRTPModeDTLS)
		}

		if !rtp.ValidSetup(v) {
			return opts, fmt.Errorf("dtls_setup: %q, допустимо %s, %s или %s", v, rtp.SetupActPass, rtp.SetupActive, rtp.SetupPassive)
		}

		opts.DTLSSetup = v
	}

	if v, ok := options["codecs"]; ok {
		for _, name := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' }) {
			codec, err := rtp.ParseCodec(name)
			if err != nil {
				return opts, fmt.Errorf("codecs: %w (поддерживаются: %s)", err, rtp.SupportedList)
			}

			opts.Codecs = append(opts.Codecs, codec)
		}

		if len(opts.Codecs) == 0 {
			return opts, fmt.Errorf("codecs: пустой список")
		}
	}

	return opts, nil
}

func (executor *Executor) rtpStart(label string, cmd Command, options map[string]string) error {
	session, err := executor.rtpSession(cmd.RTPArgs[0])
	if err != nil {
		return fmt.Errorf("rtp_start: %w", err)
	}

	remote, err := executor.exprParser.ResolveValue(cmd.RTPArgs[1])
	if err != nil {
		return fmt.Errorf("rtp_start: SDP: %w", err)
	}

	start := rtp.StartOptions{
		RemoteSDP:   remote,
		Host:        options["host"],
		DefaultHost: executor.mmHost(),
		File:        options["file"],
		Record:      recordPattern(options["record"], executor.instance),
		ToneHz:      -1, // по умолчанию — тон rtp.DefaultToneHz
	}

	if _, hasTone := options["tone"]; hasTone && start.File != "" {
		return fmt.Errorf("rtp_start: tone и file вместе не задаются: нужен либо тон, либо файл")
	}

	if v, ok := options["tone"]; ok {
		hz, err := strconv.ParseFloat(v, 64)
		if err != nil || hz < 0 || hz > 4000 || hz != math.Trunc(hz) {
			return fmt.Errorf("rtp_start: tone: ожидается целая частота в Гц от 0 (тишина) до 4000, получено %q", v)
		}

		start.ToneHz = hz
	}

	if v, ok := options["send"]; ok {
		switch v {
		case "true":
		case "false":
			start.NoSend = true
		default:
			return fmt.Errorf("rtp_start: send: ожидается true или false, получено %q", v)
		}
	}

	if err := session.Start(start); err != nil {
		return fmt.Errorf("rtp_start: %w", err)
	}

	stats := session.Stats()
	executor.tracef("[%s] rtp_start: сеанс %s, %s, %s → %s%s%s", label, session.ID(), stats.Codec, stats.Local, stats.Remote,
		srtpStartNote(session), startNotes(start, session.RecordPath()))

	return nil
}

// rtpDTMF отправляет цифры и ждёт, пока они переданы целиком
func (executor *Executor) rtpDTMF(label string, cmd Command, options map[string]string) error {
	session, err := executor.rtpSession(cmd.RTPArgs[0])
	if err != nil {
		return fmt.Errorf("rtp_dtmf: %w", err)
	}

	digits, err := executor.exprParser.ResolveValue(cmd.RTPArgs[1])
	if err != nil {
		return fmt.Errorf("rtp_dtmf: цифры: %w", err)
	}

	values := map[string]int{
		"duration": rtp.DefaultDTMFDurationMs,
		"gap":      rtp.DefaultDTMFGapMs,
		"volume":   rtp.DefaultDTMFVolume,
	}

	for name := range values {
		v, ok := options[name]
		if !ok {
			continue
		}

		n, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("rtp_dtmf: %s: ожидается целое число, получено %q", name, v)
		}

		values[name] = n
	}

	executor.tracef("[%s] rtp_dtmf: сеанс %s, цифры %q, по %d мс, пауза %d мс", label, session.ID(), digits, values["duration"], values["gap"])

	if err := session.SendDTMF(digits, values["duration"], values["gap"], values["volume"]); err != nil {
		return fmt.Errorf("rtp_dtmf: %w", err)
	}

	return nil
}

// recordPattern подставляет в имя файла записи номер клиента: {instance} → 1, 2, 3, … (значение переменной INSTANCE).
// {id} (номер RTP-сеанса) раскрывает сам rtp.Session.
func recordPattern(pattern string, instance int) string {
	return strings.ReplaceAll(pattern, "{instance}", strconv.Itoa(instance))
}

// startNotes описывает необычные режимы потока для строки лога; recordPath — файл записи с подставленным номером сеанса
func startNotes(start rtp.StartOptions, recordPath string) string {
	var notes []string

	if start.NoSend {
		notes = append(notes, "только приём")
	}

	if start.File != "" {
		notes = append(notes, "играет файл "+start.File)
	}

	if start.Record != "" {
		notes = append(notes, "запись в "+recordPath)
	}

	if len(notes) == 0 {
		return ""
	}

	return " (" + strings.Join(notes, ", ") + ")"
}

// srtpStartNote описывает шифрование потока для строки rtp_start
func srtpStartNote(session *rtp.Session) string {
	profile, rxTag, ignored := session.SRTPInfo()

	if stats := session.Stats(); stats.SRTPKeying == rtp.SRTPModeDTLS {
		return fmt.Sprintf(", SRTP DTLS: роль %s, хэндшейк идёт в фоне, RTP пойдёт после него", stats.DTLSRole)
	}

	if session.SRTPFallback() {
		return ", без шифрования: свой offer RTP/AVP с крипто, а в ответе крипто нет (best-effort SRTP, открытый RTP)"
	}

	switch {
	case profile != "":
		return fmt.Sprintf(", SRTP %s (ключ удалённой стороны: a=crypto тег %d)", profile, rxTag)
	case ignored:
		return ", без шифрования: в SDP удалённой стороны есть a=crypto, но rtp_open был без srtp"
	}

	return ""
}

// rtpFinish выполняет rtp_stats и rtp_stop: пишет итоги в лог и, если задана переменная, сохраняет их JSON
func (executor *Executor) rtpFinish(label string, cmd Command) error {
	session, err := executor.rtpSession(cmd.RTPArgs[0])
	if err != nil {
		return fmt.Errorf("%s: %w", cmd.RTPOp, err)
	}

	var stats rtp.Stats

	if cmd.RTPOp == "rtp_stop" {
		stats = session.Stop()
	} else {
		stats = session.Stats()
	}

	executor.tracef("[%s] %s: сеанс %s, отправлено %d, принято %d, потеряно %d (%.1f%%), джиттер %.2f мс%s",
		label, cmd.RTPOp, session.ID(), stats.SentPackets, stats.ReceivedPackets, stats.LostPackets, stats.LossPercent, stats.JitterMs, dtmfSummary(stats)+sourcesSummary(stats)+srtpSummary(stats))

	if cmd.RTPOp == "rtp_stop" {
		executor.noteFinal(session.ID(), stats)
	}

	if cmd.VarName != "" {
		data, _ := json.Marshal(stats)
		executor.exprParser.vars.Set(cmd.VarName, string(data))
	}

	if cmd.RTPOp == "rtp_stop" {
		if err := session.RecordError(); err != nil {
			return fmt.Errorf("rtp_stop: запись звука: %w", err)
		}
	}

	return nil
}

// sourcesSummary добавляет в строку итогов то, что объясняет необычные счётчики: несколько SSRC и чужие payload type
func sourcesSummary(stats rtp.Stats) string {
	var parts []string

	if stats.Sources > 1 {
		parts = append(parts, fmt.Sprintf("SSRC источников: %d", stats.Sources))
	}

	if stats.OtherPayloadTypes != "" {
		parts = append(parts, "чужие payload type: "+stats.OtherPayloadTypes)
	}

	if len(parts) == 0 {
		return ""
	}

	return ", " + strings.Join(parts, ", ")
}

// srtpSummary добавляет в строку итогов счётчики SRTP, если поток шифрованный
func srtpSummary(stats rtp.Stats) string {
	if stats.SRTPKeying == rtp.SRTPModeDTLS {
		if stats.DTLSError != "" {
			return fmt.Sprintf(", SRTP DTLS (%s) не установлен: %s; не расшифровано %d", stats.DTLSRole, stats.DTLSError, stats.SRTPFailedPackets)
		}

		if stats.SRTP == "" {
			return fmt.Sprintf(", SRTP DTLS (%s): хэндшейк не закончился", stats.DTLSRole)
		}

		return fmt.Sprintf(", SRTP %s по DTLS (%s, хэндшейк %.1f мс): расшифровано %d, не расшифровано %d",
			stats.SRTP, stats.DTLSRole, stats.DTLSHandshakeMs, stats.SRTPReceivedPackets, stats.SRTPFailedPackets)
	}

	if stats.SRTP == "" {
		return ""
	}

	return fmt.Sprintf(", SRTP %s: расшифровано %d, не расшифровано %d", stats.SRTP, stats.SRTPReceivedPackets, stats.SRTPFailedPackets)
}

// dtmfSummary добавляет в строку итогов цифры, если они были
func dtmfSummary(stats rtp.Stats) string {
	var parts []string

	if stats.DTMFSent != "" {
		parts = append(parts, fmt.Sprintf("DTMF отправлено %q", stats.DTMFSent))
	}

	if stats.DTMFReceived != "" {
		parts = append(parts, fmt.Sprintf("DTMF принято %q", stats.DTMFReceived))
	}

	if len(parts) == 0 {
		return ""
	}

	return ", " + strings.Join(parts, ", ")
}

// rtpSession находит сеанс по переменной-описателю (rtp) или по самому номеру
func (executor *Executor) rtpSession(expr string) (*rtp.Session, error) {
	value, err := executor.exprParser.ResolveValue(expr)
	if err != nil {
		return nil, err
	}

	id := value
	if fromHandle, err := jsonFieldPath(value, []string{"id"}); err == nil {
		id = fromHandle
	}

	session, ok := executor.rtpSessions[id]
	if !ok {
		return nil, fmt.Errorf("RTP-сеанс %q не найден: сначала выполните rtp = rtp_open()", id)
	}

	return session, nil
}

// closeRTP останавливает потоки, которые сценарий не остановил сам, чтобы порты не оставались занятыми
func (executor *Executor) closeRTP() {
	ids := make([]string, 0, len(executor.rtpSessions))
	for id := range executor.rtpSessions {
		ids = append(ids, id)
	}

	sort.Strings(ids)

	for _, id := range ids {
		session := executor.rtpSessions[id]

		if session.Running() {
			executor.tracef("RTP-сеанс %s не остановлен в сценарии: останавливаем (добавьте rtp_stop, чтобы получить итоги)", id)
		}

		executor.noteFinal(id, session.Stop())
	}

	executor.rtpSessions = nil

	executor.closeVideo()
}

// mmHost возвращает адрес MM, к которому подключён тестер: туда по умолчанию шлётся RTP, если в SDP ответа 0.0.0.0
func (executor *Executor) mmHost() string {
	if executor.conn == nil {
		return ""
	}

	return hostFromTarget(executor.conn.Target())
}

// hostFromTarget достаёт адрес из цели gRPC-соединения: "10.0.0.5:7001", "dns:///mm.local:7001"
func hostFromTarget(target string) string {
	if i := strings.Index(target, ":///"); i >= 0 {
		target = target[i+4:]
	}

	host, _, err := net.SplitHostPort(target)
	if err != nil {
		return ""
	}

	return host
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}

	sort.Strings(keys)

	return keys
}
