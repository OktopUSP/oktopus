// Package natstoken carries device IDs inside a single NATS subject token.
//
// USP Endpoint IDs and CWMP serial numbers may contain '.', which NATS uses
// to separate subject tokens, or '*' and '>', which are wildcards. IDs are
// percent-encoded when placed in a subject and decoded when read back, so
// subscriptions such as "mqtt-adapter.usp.v1.*.info" and the
// subject[len-2] parsing keep seeing exactly one token per device. IDs
// without those characters encode to themselves.
//
// This file is copied verbatim into every service that builds or parses
// device subjects; keep the copies identical.
package natstoken

import (
	"log"
	"net/url"
	"strings"
)

const hexDigits = "0123456789ABCDEF"

func Encode(id string) string {
	if strings.IndexFunc(id, func(r rune) bool { return r < 0x80 && mustEscape(byte(r)) }) < 0 {
		return id
	}
	var b strings.Builder
	b.Grow(len(id) + 8)
	for i := 0; i < len(id); i++ {
		c := id[i]
		if mustEscape(c) {
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0F])
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// Decode falls back to the raw token when it is not valid percent-encoding,
// so subjects published by a service that predates this encoding still
// resolve to the device ID they carry.
func Decode(token string) string {
	if !strings.Contains(token, "%") {
		return token
	}
	id, err := url.PathUnescape(token)
	if err != nil {
		log.Printf("natstoken: %q is not a valid encoded device ID, using it as is: %v", token, err)
		return token
	}
	return id
}

func mustEscape(c byte) bool {
	switch c {
	case '.', '*', '>', '%':
		return true
	}
	return c <= ' ' || c == 0x7F
}
