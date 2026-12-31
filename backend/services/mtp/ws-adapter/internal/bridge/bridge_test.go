package bridge

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OktopUSP/oktopus/backend/services/mtp/ws-adapter/internal/config"
	"github.com/OktopUSP/oktopus/backend/services/mtp/ws-adapter/internal/usp/usp_record"
	"github.com/gorilla/websocket"
	"github.com/nats-io/nats.go"
	"google.golang.org/protobuf/proto"
)

// fakeNats keeps the active handlers per subject
type fakeNats struct {
	mu       sync.Mutex
	next     int
	handlers map[string]map[int]func(*nats.Msg)
}

func (f *fakeNats) subscribe(subject string, h func(*nats.Msg)) (func() error, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	id := f.next
	if f.handlers[subject] == nil {
		f.handlers[subject] = make(map[int]func(*nats.Msg))
	}
	f.handlers[subject][id] = h
	return func() error {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.handlers[subject], id)
		return nil
	}, nil
}

func (f *fakeNats) active(subject string) (hs []func(*nats.Msg)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.handlers[subject] {
		hs = append(hs, h)
	}
	return hs
}

// startTestBridge runs a bridge against a local websocket server and returns the server side of each
// connection the bridge establishes
func startTestBridge(t *testing.T) (*Bridge, *fakeNats, <-chan *websocket.Conn) {
	t.Helper()
	conns := make(chan *websocket.Conn, 10)
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		conns <- c
	}))
	t.Cleanup(srv.Close)

	host, port, _ := strings.Cut(strings.TrimPrefix(srv.URL, "http://"), ":")
	fn := &fakeNats{handlers: make(map[string]map[int]func(*nats.Msg))}
	b := NewBridge(func(string, []byte) error { return nil }, fn.subscribe, context.Background(),
		config.Ws{Addr: host, Port: ":" + port, Route: "/ws/controller"}, nil)
	b.StartBridge(b.Ws.Port, false)
	return b, fn, conns
}

func waitConn(t *testing.T, conns <-chan *websocket.Conn) *websocket.Conn {
	t.Helper()
	select {
	case c := <-conns:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("bridge did not connect")
		return nil
	}
}

func waitSubscribed(t *testing.T, fn *fakeNats, subject string) []func(*nats.Msg) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if hs := fn.active(subject); len(hs) > 0 {
			return hs
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no subscription on %s", subject)
	return nil
}

func TestReconnect(t *testing.T) {
	closeWith := func(code int) func(*websocket.Conn) {
		return func(c *websocket.Conn) {
			c.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(code, ""))
			c.Close()
		}
	}
	tests := map[string]func(*websocket.Conn){
		"no status (1005)":  closeWith(websocket.CloseNoStatusReceived),
		"going away (1001)": closeWith(websocket.CloseGoingAway),
		"restart (1012)":    closeWith(websocket.CloseServiceRestart),
		"abnormal (1006)":   func(c *websocket.Conn) { c.Close() },
	}
	for name, disconnect := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, fn, conns := startTestBridge(t)

			first := waitConn(t, conns)
			waitSubscribed(t, fn, NATS_WS_ADAPTER_SUBJECT_PREFIX+"rtt")
			b.NewDevQMutex.Lock()
			b.NewDeviceQueue["unanswered"] = ""
			b.NewDevQMutex.Unlock()
			disconnect(first)

			second := waitConn(t, conns)
			defer second.Close()
			waitSubscribed(t, fn, NATS_WS_ADAPTER_SUBJECT_PREFIX+"rtt")

			// the subscriptions of the first connection are gone, a message is sent only once
			for _, subject := range []string{"*.info", "*.api", "rtt"} {
				if n := len(fn.active(NATS_WS_ADAPTER_SUBJECT_PREFIX + subject)); n != 1 {
					t.Errorf("%d subscriptions on %s after reconnect, want 1", n, subject)
				}
			}
			fn.active(NATS_WS_ADAPTER_SUBJECT_PREFIX + "*.api")[0](&nats.Msg{Data: []byte("hello")})
			second.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, data, err := second.ReadMessage(); err != nil || string(data) != "hello" {
				t.Fatalf("got %q, %v", data, err)
			}

			b.NewDevQMutex.Lock()
			defer b.NewDevQMutex.Unlock()
			if len(b.NewDeviceQueue) != 0 {
				t.Errorf("requests of the lost connection still pending: %v", b.NewDeviceQueue)
			}
		})
	}
}

// *.info and *.api are separate NATS subscriptions, their callbacks run concurrently with each other and
// with the read loop (run with -race)
func TestConcurrentMessages(t *testing.T) {
	_, fn, conns := startTestBridge(t)
	server := waitConn(t, conns)
	defer server.Close()
	waitSubscribed(t, fn, NATS_WS_ADAPTER_SUBJECT_PREFIX+"rtt")

	info := fn.active(NATS_WS_ADAPTER_SUBJECT_PREFIX + "*.info")[0]
	api := fn.active(NATS_WS_ADAPTER_SUBJECT_PREFIX + "*.api")[0]
	response, err := proto.Marshal(&usp_record.Record{
		FromId:     "dev-1",
		RecordType: &usp_record.Record_NoSessionContext{NoSessionContext: &usp_record.NoSessionContextRecord{}},
	})
	if err != nil {
		t.Fatal(err)
	}

	const n = 500
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := 0; i < n; i++ {
			info(&nats.Msg{Subject: fmt.Sprintf("ws-adapter.usp.v1.dev-%d.info", i%5), Data: []byte("info")})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < n; i++ {
			api(&nats.Msg{Data: []byte("api")})
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < n; i++ {
			if err := server.WriteMessage(websocket.BinaryMessage, response); err != nil {
				t.Error(err)
				return
			}
		}
	}()

	server.SetReadDeadline(time.Now().Add(10 * time.Second))
	for i := 0; i < 2*n; i++ {
		if _, _, err := server.ReadMessage(); err != nil {
			t.Fatalf("after %d messages: %v", i, err)
		}
	}
	wg.Wait()
}

func TestNextRetry(t *testing.T) {
	d := WS_RETRY_MIN
	for i := 0; i < 10; i++ {
		next := nextRetry(d)
		if next < d || next > WS_RETRY_MAX {
			t.Fatalf("%s after %s", next, d)
		}
		d = next
	}
	if d != WS_RETRY_MAX {
		t.Fatalf("delay ends at %s, want %s", d, WS_RETRY_MAX)
	}
}
