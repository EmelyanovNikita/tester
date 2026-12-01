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
		{"нет a=crypto у удалённой стороны", "r = rtp_open(srtp = \"sdes\")\np = rtp_open()\nrtp_start(r, p.sdp)\n", "в SDP удалённой стороны нет a=crypto"},
		{"offer без srtp", "p = rtp_open()\nr = rtp_open(offer = p.sdp)\n", "offer задаётся только вместе с srtp = \"sdes\""},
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
		{"нет a=fingerprint", "r = rtp_open(srtp = \"dtls\")\np = rtp_open()\nrtp_start(r, p.sdp)\n", "в SDP удалённой стороны нет a=fingerprint"},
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
