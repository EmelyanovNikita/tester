package scenario

import (
	"strings"
	"testing"
)

// Два сеанса тестера с srtp = "sdes" шлют друг другу SRTP через loopback:
// у каждого tx — свой ключ, rx — ключ из SDP другого
func TestSRTPEndToEnd(t *testing.T) {
	executor, parser := newRTPExecutor(t)

	script := `
a = rtp_open(codecs = "PCMA,PCMU,telephone-event", dtmf_pt = 96, ptime = 20, srtp = "sdes")
b = rtp_open(codecs = "PCMA,telephone-event", dtmf_pt = 96, srtp = "sdes")
rtp_start(a, b.sdp, tone = 440)
rtp_start(b, a.sdp, tone = 1000)
sleep(0.3)
rtp_dtmf(b, "1R")
sleep(0.2)
sa = rtp_stop(a)
sb = rtp_stop(b)
a_srtp = sa.srtp
b_srtp = sb.srtp
a_rx = sa.srtp_received_packets
b_rx = sb.srtp_received_packets
a_fail = sa.srtp_failed_packets
b_fail = sb.srtp_failed_packets
a_received = sa.received_packets
b_received = sb.received_packets
a_lost = sa.lost_packets
a_dtmf = sa.dtmf_received
`

	if err := runRTPScript(t, executor, parser, script); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	get := func(name string) string {
		value, _ := varValue(executor, name)
		return value
	}

	for _, leg := range []string{"a", "b"} {
		if got := get(leg + "_srtp"); got != "AES_CM_128_HMAC_SHA1_80" {
			t.Errorf("%s: srtp = %q", leg, got)
		}

		rx, ok := atoi(get(leg + "_rx"))
		if !ok || rx < 10 {
			t.Errorf("%s: srtp_received_packets = %q, ожидалось >= 10", leg, get(leg+"_rx"))
		}

		if got := get(leg + "_fail"); got != "0" {
			t.Errorf("%s: srtp_failed_packets = %q", leg, got)
		}

		// расшифрованные пакеты дальше обрабатываются как обычный RTP
		if received, ok := atoi(get(leg + "_received")); !ok || received < 10 {
			t.Errorf("%s: received_packets = %q", leg, get(leg+"_received"))
		}
	}

	if got := get("a_lost"); got != "0" {
		t.Errorf("a: lost_packets = %q", got)
	}

	// DTMF-пакеты шифруются тем же контекстом и доходят
	if got := get("a_dtmf"); got != "1R" {
		t.Errorf("a: dtmf_received = %q, ожидалось \"1R\"", got)
	}
}

// Открытый RTP на SRTP-приёмник: все пакеты отбрасываются как не расшифрованные
func TestSRTPReceiverRejectsPlain(t *testing.T) {
	executor, parser := newRTPExecutor(t)

	script := `
a = rtp_open(codecs = "PCMA", srtp = "sdes")
b = rtp_open(codecs = "PCMA", srtp = "sdes")
p = rtp_open(codecs = "PCMA")
rtp_start(a, b.sdp, send = false)
rtp_start(p, a.sdp, tone = 440)
sleep(0.3)
sa = rtp_stop(a)
sp = rtp_stop(p)
rtp_stop(b)
a_rx = sa.srtp_received_packets
a_fail = sa.srtp_failed_packets
a_received = sa.received_packets
p_srtp = sp.srtp
`

	if err := runRTPScript(t, executor, parser, script); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	get := func(name string) string {
		value, _ := varValue(executor, name)
		return value
	}

	if fail, ok := atoi(get("a_fail")); !ok || fail == 0 {
		t.Errorf("srtp_failed_packets = %q, ожидалось > 0", get("a_fail"))
	}

	if get("a_rx") != "0" || get("a_received") != "0" {
		t.Errorf("srtp_received_packets = %q, received_packets = %q, ожидалось 0", get("a_rx"), get("a_received"))
	}

	// у открытого сеанса a=crypto удалённой стороны игнорируется
	if got := get("p_srtp"); got != "" {
		t.Errorf("p: srtp = %q", got)
	}
}

func TestSRTPScenarioErrors(t *testing.T) {
	cases := []struct {
		name   string
		script string
		want   string
	}{
		{"неизвестный режим", "r = rtp_open(srtp = \"zrtp\")\n", "srtp: поддерживаются \"sdes\" (SDES) и \"dtls\""},
		{"нет a=crypto у удалённой стороны", "r = rtp_open(srtp = \"sdes\", transport = \"RTP/SAVP\")\np = rtp_open()\nrtp_start(r, p.sdp)\n", "в SDP удалённой стороны нет a=crypto"},
		{"answer_mangle без offer", "r = rtp_open(srtp = \"sdes\", answer_mangle = \"crypto_two\")\n", "answer_mangle задаётся только вместе с offer"},
		{"неизвестный answer_mangle", "p = rtp_open(srtp = \"sdes\")\nr = rtp_open(srtp = \"sdes\", offer = p.sdp, answer_mangle = \"x\")\n", "answer_mangle: \"x\""},
		{"answer_mangle не того режима", "p = rtp_open(srtp = \"sdes\")\nr = rtp_open(srtp = \"sdes\", offer = p.sdp, answer_mangle = \"no_setup\")\n", "только вместе с srtp = \"dtls\""},
		{"неизвестный transport", "r = rtp_open(transport = \"RTP/XYZ\")\n", "transport: \"RTP/XYZ\""},
		{"ответ на offer без a=crypto", "p = rtp_open()\nr = rtp_open(srtp = \"sdes\", offer = p.sdp)\n", "в offer нет a=crypto"},
	}

	for _, c := range cases {
		executor, parser := newRTPExecutor(t)

		err := runRTPScript(t, executor, parser, c.script)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: ожидалась ошибка с %q, получили: %v", c.name, c.want, err)
		}
	}
}

// Два сеанса тестера с srtp = "dtls" через loopback: a предлагает actpass, b отвечает passive,
// a становится DTLS-клиентом, ключи SRTP выводятся из хэндшейка
func TestDTLSEndToEnd(t *testing.T) {
	executor, parser := newRTPExecutor(t)

	script := `
a = rtp_open(codecs = "PCMA,PCMU,telephone-event", dtmf_pt = 96, ptime = 20, srtp = "dtls")
b = rtp_open(codecs = "PCMA,telephone-event", dtmf_pt = 96, srtp = "dtls", dtls_setup = "passive")
rtp_start(a, b.sdp, tone = 440)
rtp_start(b, a.sdp, tone = 1000)
sleep(0.5)
rtp_dtmf(b, "1R")
sleep(0.2)
sa = rtp_stop(a)
sb = rtp_stop(b)
a_srtp = sa.srtp
b_srtp = sb.srtp
a_keying = sa.srtp_keying
b_keying = sb.srtp_keying
a_role = sa.dtls_role
b_role = sb.dtls_role
a_rx = sa.srtp_received_packets
b_rx = sb.srtp_received_packets
a_fail = sa.srtp_failed_packets
b_fail = sb.srtp_failed_packets
a_ms = sa.dtls_handshake_ms
a_dtmf = sa.dtmf_received
`

	if err := runRTPScript(t, executor, parser, script); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	get := func(name string) string {
		value, _ := varValue(executor, name)
		return value
	}

	for _, leg := range []string{"a", "b"} {
		if got := get(leg + "_srtp"); got != "AES_CM_128_HMAC_SHA1_80" {
			t.Errorf("%s: srtp = %q", leg, got)
		}

		if got := get(leg + "_keying"); got != "dtls" {
			t.Errorf("%s: srtp_keying = %q", leg, got)
		}

		if rx, ok := atoi(get(leg + "_rx")); !ok || rx < 10 {
			t.Errorf("%s: srtp_received_packets = %q", leg, get(leg+"_rx"))
		}

		if got := get(leg + "_fail"); got != "0" {
			t.Errorf("%s: srtp_failed_packets = %q", leg, got)
		}
	}

	if get("a_role") != "client" || get("b_role") != "server" {
		t.Errorf("роли: a %q, b %q", get("a_role"), get("b_role"))
	}

	if get("a_ms") == "" || get("a_ms") == "0" {
		t.Errorf("dtls_handshake_ms = %q", get("a_ms"))
	}

	if got := get("a_dtmf"); got != "1R" {
		t.Errorf("a: dtmf_received = %q", got)
	}
}

func TestDTLSScenarioErrors(t *testing.T) {
	cases := []struct {
		name   string
		script string
		want   string
	}{
		{"dtls_setup без dtls", "r = rtp_open(srtp = \"sdes\", dtls_setup = \"passive\")\n", "dtls_setup задаётся только вместе с srtp = \"dtls\""},
		{"неверный dtls_setup", "r = rtp_open(srtp = \"dtls\", dtls_setup = \"holdconn\")\n", "dtls_setup: \"holdconn\""},
		{"нет a=fingerprint", "r = rtp_open(srtp = \"dtls\", transport = \"UDP/TLS/RTP/SAVP\")\np = rtp_open()\nrtp_start(r, p.sdp)\n", "в SDP удалённой стороны нет a=fingerprint"},
		{"dtls-ответ на offer без a=fingerprint", "p = rtp_open()\nr = rtp_open(srtp = \"dtls\", offer = p.sdp)\n", "в offer нет a=fingerprint"},
	}

	for _, c := range cases {
		executor, parser := newRTPExecutor(t)

		err := runRTPScript(t, executor, parser, c.script)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: ожидалась ошибка с %q, получили: %v", c.name, c.want, err)
		}
	}
}

// Плечо B как у MM: a — offerer с a=crypto, b отвечает на его offer (offer = a.sdp) своим ключом с тегом из offer;
// rx-ключи берутся из SDP другой стороны, шифрование идёт в обе стороны
func TestSRTPAnswerToOffer(t *testing.T) {
	executor, parser := newRTPExecutor(t)

	script := `
a = rtp_open(codecs = "PCMA", srtp = "sdes")
b = rtp_open(codecs = "PCMA", srtp = "sdes", offer = a.sdp)
rtp_start(a, b.sdp, tone = 440)
rtp_start(b, a.sdp, tone = 1000)
sleep(0.3)
sa = rtp_stop(a)
sb = rtp_stop(b)
a_srtp = sa.srtp
b_srtp = sb.srtp
a_rx = sa.srtp_received_packets
b_rx = sb.srtp_received_packets
a_fail = sa.srtp_failed_packets
b_fail = sb.srtp_failed_packets
`

	if err := runRTPScript(t, executor, parser, script); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	get := func(name string) string {
		value, _ := varValue(executor, name)
		return value
	}

	for _, leg := range []string{"a", "b"} {
		if got := get(leg + "_srtp"); got != "AES_CM_128_HMAC_SHA1_80" {
			t.Errorf("%s: srtp = %q", leg, got)
		}

		if rx, ok := atoi(get(leg + "_rx")); !ok || rx < 10 {
			t.Errorf("%s: srtp_received_packets = %q, ожидалось >= 10", leg, get(leg+"_rx"))
		}

		if got := get(leg + "_fail"); got != "0" {
			t.Errorf("%s: srtp_failed_packets = %q", leg, got)
		}
	}
}

// Плечо B с DTLS: a — offerer UDP/TLS/RTP/SAVP (как offer MM при srtp_offer_keying dtls), b отвечает на него
// (offer = a.sdp, dtls_setup = "passive"); профиль ответа повторяет offer, хэндшейк проходит, SRTP идёт
func TestDTLSAnswerToOffer(t *testing.T) {
	executor, parser := newRTPExecutor(t)

	script := `
a = rtp_open(codecs = "PCMA", srtp = "dtls", transport = "UDP/TLS/RTP/SAVP")
b = rtp_open(codecs = "PCMA", srtp = "dtls", dtls_setup = "passive", offer = a.sdp)
b_sdp = b.sdp
rtp_start(a, b.sdp, tone = 440)
rtp_start(b, a.sdp, tone = 1000)
sleep(0.4)
sa = rtp_stop(a)
sb = rtp_stop(b)
a_srtp = sa.srtp
b_srtp = sb.srtp
b_role = sb.dtls_role
a_rx = sa.srtp_received_packets
b_rx = sb.srtp_received_packets
`

	if err := runRTPScript(t, executor, parser, script); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	get := func(name string) string {
		value, _ := varValue(executor, name)
		return value
	}

	if sdpB := get("b_sdp"); !strings.Contains(sdpB, " UDP/TLS/RTP/SAVP ") || !strings.Contains(sdpB, "a=setup:passive") {
		t.Errorf("ответ b:\n%s", sdpB)
	}

	if get("a_srtp") != "AES_CM_128_HMAC_SHA1_80" || get("b_srtp") != "AES_CM_128_HMAC_SHA1_80" || get("b_role") != "server" {
		t.Errorf("srtp a %q b %q, роль b %q", get("a_srtp"), get("b_srtp"), get("b_role"))
	}

	for _, leg := range []string{"a", "b"} {
		if rx, ok := atoi(get(leg + "_rx")); !ok || rx < 10 {
			t.Errorf("%s: srtp_received_packets = %q", leg, get(leg+"_rx"))
		}
	}
}

// Опции rtp_open для негативных проверок MM: transport, answer_mangle, открытый ответ на offer и sdp_plain
func TestAnswerOptionsInScenario(t *testing.T) {
	executor, parser := newRTPExecutor(t)

	script := `
o_sdes = rtp_open(codecs = "PCMA", srtp = "sdes", transport = "RTP/SAVP")
o_dtls = rtp_open(codecs = "PCMA", srtp = "dtls", transport = "UDP/TLS/RTP/SAVP")
wrong_tag = rtp_open(codecs = "PCMA", srtp = "sdes", offer = o_sdes.sdp, answer_mangle = "crypto_wrong_tag")
two = rtp_open(codecs = "PCMA", srtp = "sdes", offer = o_sdes.sdp, answer_mangle = "crypto_two")
actpass = rtp_open(codecs = "PCMA", srtp = "dtls", dtls_setup = "actpass", offer = o_dtls.sdp)
no_fp = rtp_open(codecs = "PCMA", srtp = "dtls", offer = o_dtls.sdp, answer_mangle = "no_fingerprint")
plain = rtp_open(codecs = "PCMA", offer = o_sdes.sdp)
s_wrong_tag = wrong_tag.sdp
s_two = two.sdp
s_actpass = actpass.sdp
s_no_fp = no_fp.sdp
s_plain = plain.sdp
s_reinvite = o_sdes.sdp_plain
`

	if err := runRTPScript(t, executor, parser, script); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	get := func(name string) string {
		value, _ := varValue(executor, name)
		return value
	}

	checks := []struct {
		name     string
		want     []string
		mustNot  []string
		cryptoNo int
	}{
		{"s_wrong_tag", []string{" RTP/SAVP ", "a=crypto:2 AES_CM_128_HMAC_SHA1_80"}, []string{"a=crypto:1 "}, 1},
		{"s_two", []string{" RTP/SAVP ", "a=crypto:1 ", "a=crypto:2 "}, nil, 2},
		{"s_actpass", []string{" UDP/TLS/RTP/SAVP ", "a=fingerprint:", "a=setup:actpass"}, []string{"a=crypto"}, 0},
		{"s_no_fp", []string{" UDP/TLS/RTP/SAVP ", "a=setup:active"}, []string{"a=fingerprint", "a=crypto"}, 0},
		{"s_plain", []string{" RTP/SAVP "}, []string{"a=crypto", "a=fingerprint", "a=setup"}, 0},
		{"s_reinvite", []string{" RTP/AVP ", "o=tester 0 1 "}, []string{"a=crypto", "RTP/SAVP"}, 0},
	}

	for _, c := range checks {
		text := get(c.name)

		for _, want := range c.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s: нет %q:\n%s", c.name, want, text)
			}
		}

		for _, bad := range c.mustNot {
			if strings.Contains(text, bad) {
				t.Errorf("%s: есть %q:\n%s", c.name, bad, text)
			}
		}

		if n := strings.Count(text, "a=crypto:"); n != c.cryptoNo {
			t.Errorf("%s: строк a=crypto %d, ожидалось %d", c.name, n, c.cryptoNo)
		}
	}
}
