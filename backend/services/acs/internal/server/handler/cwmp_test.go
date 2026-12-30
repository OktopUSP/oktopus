package handler

import (
	"crypto/tls"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"oktopUSP/backend/services/acs/internal/config"

	"github.com/nats-io/nats.go"
)

const informBody = `<?xml version="1.0" encoding="UTF-8"?>
<soap-env:Envelope xmlns:soap-env="http://schemas.xmlsoap.org/soap/envelope/" xmlns:cwmp="urn:dslforum-org:cwmp-1-0">
  <soap-env:Header><cwmp:ID soap-env:mustUnderstand="1">1</cwmp:ID></soap-env:Header>
  <soap-env:Body>
    <cwmp:Inform>
      <DeviceId>
        <Manufacturer>Test</Manufacturer>
        <OUI>000000</OUI>
        <ProductClass>Test</ProductClass>
        <SerialNumber>SN-COOKIE-TEST</SerialNumber>
      </DeviceId>
      <Event><EventStruct><EventCode>2 PERIODIC</EventCode><CommandKey></CommandKey></EventStruct></Event>
      <MaxEnvelopes>1</MaxEnvelopes>
      <RetryCount>0</RetryCount>
      <ParameterList></ParameterList>
    </cwmp:Inform>
  </soap-env:Body>
</soap-env:Envelope>`

func newTestHandler() *Handler {
	return NewHandler(
		func(string, []byte) error { return nil },
		func(string, func(*nats.Msg)) error { return nil },
		config.Acs{},
	)
}

func sessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == "oktopus" {
			return c
		}
	}
	t.Fatal("Inform response did not set the session cookie")
	return nil
}

func TestInformSessionCookieSecureFollowsConnection(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(r *http.Request)
		secure bool
	}{
		{name: "plain http", setup: func(r *http.Request) {}, secure: false},
		{name: "direct tls", setup: func(r *http.Request) { r.TLS = &tls.ConnectionState{} }, secure: true},
		{name: "tls terminated by a proxy", setup: func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") }, secure: true},
		{name: "proxy forwarding plain http", setup: func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "http") }, secure: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newTestHandler()
			req := httptest.NewRequest(http.MethodPost, "/acs", strings.NewReader(informBody))
			tt.setup(req)
			rec := httptest.NewRecorder()

			h.CwmpHandler(rec, req)

			c := sessionCookie(t, rec)
			if c.Value != "SN-COOKIE-TEST" {
				t.Fatalf("cookie value = %q, want the serial number", c.Value)
			}
			if c.Secure != tt.secure {
				t.Fatalf("cookie Secure = %v, want %v", c.Secure, tt.secure)
			}
		})
	}
}

// A CPE on plain HTTP must be able to continue the session with the cookie it
// received in the Inform response.
func TestSessionContinuesOverPlainHTTP(t *testing.T) {
	h := newTestHandler()

	inform := httptest.NewRequest(http.MethodPost, "/acs", strings.NewReader(informBody))
	rec := httptest.NewRecorder()
	h.CwmpHandler(rec, inform)
	c := sessionCookie(t, rec)

	next := httptest.NewRequest(http.MethodPost, "/acs", strings.NewReader(""))
	next.AddCookie(c)
	rec = httptest.NewRecorder()
	h.CwmpHandler(rec, next)

	if rec.Code == http.StatusUnauthorized {
		t.Fatalf("empty POST with the session cookie was rejected with %d", rec.Code)
	}
}

// The cwmp:ID of the request is echoed in the InformResponse. Markup in it
// must come back escaped, and the response must be declared as XML.
func TestInformResponseEscapesRequestID(t *testing.T) {
	h := newTestHandler()
	body := strings.Replace(informBody, ">1</cwmp:ID>", ">a&lt;b xmlns=\"x\"&gt;&amp;100%s</cwmp:ID>", 1)
	req := httptest.NewRequest(http.MethodPost, "/acs", strings.NewReader(body))
	rec := httptest.NewRecorder()

	h.CwmpHandler(rec, req)

	if ct := rec.Header().Get("Content-Type"); ct != "text/xml; charset=utf-8" {
		t.Fatalf("Content-Type = %q, want text/xml", ct)
	}
	got := rec.Body.String()
	want := `<cwmp:ID soap:mustUnderstand="1">a&lt;b xmlns=&#34;x&#34;&gt;&amp;100%s</cwmp:ID>`
	if !strings.Contains(got, want) {
		t.Fatalf("InformResponse does not contain the escaped ID.\nwant: %s\ngot: %s", want, got)
	}
	var parsed struct{}
	if err := xml.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatalf("InformResponse is not well-formed XML: %v", err)
	}
}
