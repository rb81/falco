// This file tests the channel-only metadata: identifiers, actions and sockets.
package pluginmeta

import (
	"strings"
	"testing"
)

const channelHead = `id: mail
name: Mail
version: 1.0.0
adapter: channel
purpose: Send mail.
identifiers: [email]
`

const channelBody = `permissions:
  helpers: [tcp, log]
  sockets:
    - { name: out, host_setting: host, port_setting: port, security_setting: security }
  socket_secrets: [password]
settings:
  - { name: host, label: Host, type: string, required: true }
  - { name: port, label: Port, type: integer, required: true }
  - { name: security, label: Security, type: enum, options: [tls, starttls], required: true }
  - { name: password, label: Password, type: secret, required: true }
`

// TestChannelMetadata checks a valid channel plugin and the rejected variants.
func TestChannelMetadata(t *testing.T) {
	good := channelHead + channelBody + "actions:\n  - name: poll\n    description: Make a poll.\n    class: send\n    schedulable: true\n    fields:\n      - { name: question, type: string, required: true, max_length: 100 }\n"
	m, err := Parse(strings.NewReader(plugin(good)))
	if err != nil || len(m.Actions) != 1 || len(m.Permissions.Sockets) != 1 || !m.Actions[0].Schedulable {
		t.Fatalf("good plugin rejected: %v", err)
	}
	bad := map[string]string{
		"no identifiers":     strings.Replace(channelHead, "identifiers: [email]\n", "", 1) + channelBody,
		"unknown identifier": strings.Replace(channelHead, "[email]", "[fax]", 1) + channelBody,
		"reserved action":    good + "  - { name: send, description: x, class: send }\n",
		"bad class":          channelHead + channelBody + "actions:\n  - { name: a, description: x, class: root }\n",
		"scheduled read":     channelHead + channelBody + "actions:\n  - { name: a, description: x, class: read, schedulable: true }\n",
		"enum no options":    channelHead + channelBody + "actions:\n  - name: a\n    description: x\n    class: write\n    fields: [{ name: f, type: enum }]\n",
		"tcp without socket": strings.Replace(channelHead+channelBody, "  sockets:\n    - { name: out, host_setting: host, port_setting: port, security_setting: security }\n", "", 1),
		"plain security":     strings.Replace(channelHead+channelBody, "options: [tls, starttls]", "options: [tls, none]", 1),
		"port not integer":   strings.Replace(channelHead+channelBody, "name: port, label: Port, type: integer", "name: port, label: Port, type: string", 1),
		"secret unbound":     strings.Replace(channelHead+channelBody, "  socket_secrets: [password]\n", "", 1),
		"actions elsewhere":  strings.Replace(channelHead, "adapter: channel", "adapter: calendar", 1) + "permissions:\n  helpers: [log]\nactions: []\n",
		"files elsewhere":    strings.Replace(channelHead, "adapter: channel", "adapter: calendar", 1) + "permissions:\n  helpers: [log]\nattachments: true\n",
	}
	for name, src := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(strings.NewReader(plugin(src))); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

// TestCalendarMailMetadata checks the invitation-mail declaration.
func TestCalendarMailMetadata(t *testing.T) {
	body := channelBody + "  - { name: from_address, label: From, type: string, required: true }\n"
	good := channelHead + "calendar_mail: true\nsender_setting: from_address\n" + body
	m, err := Parse(strings.NewReader(plugin(good)))
	if err != nil || !m.CalendarMail || m.SenderSetting != "from_address" {
		t.Fatalf("good plugin rejected: %v", err)
	}
	bad := map[string]string{
		"no sender":      channelHead + "calendar_mail: true\n" + body,
		"unknown sender": channelHead + "calendar_mail: true\nsender_setting: nope\n" + body,
		"secret sender":  channelHead + "calendar_mail: true\nsender_setting: password\n" + body,
		"elsewhere":      strings.Replace(channelHead, "adapter: channel", "adapter: calendar", 1) + "permissions:\n  helpers: [log]\ncalendar_mail: true\n",
	}
	for name, src := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(strings.NewReader(plugin(src))); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

// TestChannelAccessLevels checks sending needs the highest level.
func TestChannelAccessLevels(t *testing.T) {
	if DefaultAccess("channel") != AccessRead || AccessAllows("channel", AccessReadWrite, ClassSend) || !AccessAllows("channel", AccessSend, ClassSend) {
		t.Fatal("channel levels wrong")
	}
}

const inboundGood = "inbound:\n  scale: [malicious, undetermined, benign]\n  checks: [Phishing]\n  quarantine_at: undetermined\n  threshold_setting: level\n"
const inboundSetting = "  - { name: level, label: Level, type: enum, options: [all, undetermined, malicious], default: undetermined }\n"

// TestInboundMetadata checks the inbound declaration and its rejected variants.
func TestInboundMetadata(t *testing.T) {
	head := channelHead + channelBody + inboundSetting
	m, err := Parse(strings.NewReader(plugin(head + inboundGood)))
	if err != nil || m.Inbound == nil || m.Inbound.QuarantineAt != "undetermined" {
		t.Fatalf("good inbound rejected: %v", err)
	}
	bad := map[string]string{
		"one verdict":       strings.Replace(inboundGood, "[malicious, undetermined, benign]", "[malicious]", 1),
		"duplicate verdict": strings.Replace(inboundGood, "undetermined, benign", "malicious, benign", 1),
		"no checks":         strings.Replace(inboundGood, "[Phishing]", "[]", 1),
		"quarantine benign": strings.Replace(inboundGood, "quarantine_at: undetermined", "quarantine_at: benign", 1),
		"unknown threshold": strings.Replace(inboundGood, "quarantine_at: undetermined", "quarantine_at: odd", 1),
		"setting missing":   strings.Replace(inboundGood, "threshold_setting: level", "threshold_setting: nope", 1),
	}
	for name, in := range bad {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(strings.NewReader(plugin(head + in))); err == nil {
				t.Fatal("expected error")
			}
		})
	}
	badOption := strings.Replace(inboundSetting, "options: [all,", "options: [benign,", 1)
	if _, err := Parse(strings.NewReader(plugin(channelHead + channelBody + badOption + inboundGood))); err == nil {
		t.Fatal("a threshold option of the least severe verdict must be rejected")
	}
}

// TestPairing checks pair_group and shared settings are validated.
func TestPairing(t *testing.T) {
	head := strings.Replace(channelHead, "identifiers: [email]\n", "identifiers: [email]\npair_group: email\n", 1)
	m, err := Parse(strings.NewReader(plugin(head + channelBody)))
	if err != nil || m.PairGroup != "email" {
		t.Fatalf("good pair group rejected: %v", err)
	}
	if _, err := Parse(strings.NewReader(plugin(strings.Replace(head, "pair_group: email", "pair_group: Bad Group", 1) + channelBody))); err == nil {
		t.Fatal("a malformed pair_group must be rejected")
	}
	marked := strings.Replace(channelBody, "{ name: password, label: Password,", "{ name: password, shared: true, label: Password,", 1)
	if _, err := Parse(strings.NewReader(plugin(head + marked))); err != nil {
		t.Fatalf("a shared setting in a pair group was rejected: %v", err)
	}
	if _, err := Parse(strings.NewReader(plugin(channelHead + marked))); err == nil {
		t.Fatal("a shared setting without pair_group must be rejected")
	}
}
