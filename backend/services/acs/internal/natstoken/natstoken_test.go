package natstoken

import (
	"strings"
	"testing"
)

func TestEncodeLeavesPlainIDsUnchanged(t *testing.T) {
	for _, id := range []string{"oktopus-0-mqtt", "usp::test-agent", "proto::oktopus", "self::$x", "00D09E-ABC_123", "çé"} {
		if got := Encode(id); got != id {
			t.Errorf("Encode(%q) = %q, want unchanged", id, got)
		}
	}
}

func TestEncode(t *testing.T) {
	cases := map[string]string{
		"os::000F94-AM.TEST123": "os::000F94-AM%2ETEST123",
		"a*b>c":                 "a%2Ab%3Ec",
		"100%":                  "100%25",
		"with space\tand\x7f":   "with%20space%09and%7F",
	}
	for id, want := range cases {
		if got := Encode(id); got != want {
			t.Errorf("Encode(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestEncodedTokenIsSingleSubjectToken(t *testing.T) {
	for _, id := range []string{"os::000F94-AM.TEST123", "a.b.c", "*", ">", "x y", "%2E", "é.ü"} {
		token := Encode(id)
		if strings.ContainsAny(token, ".*> \t\r\n") {
			t.Errorf("Encode(%q) = %q still contains a subject separator or wildcard", id, token)
		}
	}
}

func TestDecodeRoundTrip(t *testing.T) {
	for _, id := range []string{"oktopus-0-mqtt", "os::000F94-AM.TEST123", "a*b>c", "100%", "%2E", "x y", "é.ü", "with%20literal"} {
		if got := Decode(Encode(id)); got != id {
			t.Errorf("Decode(Encode(%q)) = %q", id, got)
		}
	}
}

func TestDecodeFallsBackToRawToken(t *testing.T) {
	for _, token := range []string{"%ZZ", "abc%", "50%off"} {
		if got := Decode(token); got != token {
			t.Errorf("Decode(%q) = %q, want raw token", token, got)
		}
	}
}

func TestDeviceSurvivesSubjectParsing(t *testing.T) {
	id := "os::000F94-AM.TEST123"
	subject := "mqtt-adapter.usp.v1." + Encode(id) + ".info"
	parts := strings.Split(subject, ".")
	if len(parts) != 5 {
		t.Fatalf("subject %q has %d tokens, want 5", subject, len(parts))
	}
	if got := Decode(parts[len(parts)-2]); got != id {
		t.Fatalf("device from subject = %q, want %q", got, id)
	}
}
