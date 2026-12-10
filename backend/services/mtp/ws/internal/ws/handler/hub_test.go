package handler

import (
	"encoding/json"
	"testing"
	"time"
)

// hub: reconnects of the same EID, single close, status resync
func newTestHub(t *testing.T) *Hub {
	t.Helper()
	ceid = "oktopusController"
	h := newHub()
	go h.run()
	return h
}

func client(h *Hub, eid string, buf int) *Client {
	return &Client{hub: h, eid: eid, send: make(chan message, buf)}
}

func recvStatus(t *testing.T, c *Client) deviceStatus {
	t.Helper()
	select {
	case m := <-c.send:
		var s deviceStatus
		if err := json.Unmarshal(m.data, &s); err != nil {
			t.Fatalf("no status: %q", m.data)
		}
		return s
	case <-time.After(2 * time.Second):
		t.Fatal("no status received")
	}
	return deviceStatus{}
}

// CPE reconnects before the server noticed the old connection is gone
func TestReconnectSameEID(t *testing.T) {
	h := newTestHub(t)
	ctrl := client(h, ceid, 64)
	h.register <- ctrl
	old := client(h, "os::00040E-A", 4)
	h.register <- old
	if s := recvStatus(t, ctrl); s.Status != ONLINE {
		t.Fatalf("%v", s)
	}
	fresh := client(h, "os::00040E-A", 4)
	h.register <- fresh
	if s := recvStatus(t, ctrl); s.Status != ONLINE {
		t.Fatalf("%v", s)
	}
	// a late unregister of the old connection must not remove the new one or report offline
	h.unregister <- old
	h.broadcast <- message{eid: "os::00040E-A", data: []byte("x")}
	select {
	case m := <-fresh.send:
		if string(m.data) != "x" {
			t.Fatalf("%q", m.data)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("new connection not reachable after unregister of the old one")
	}
	select {
	case m := <-ctrl.send:
		t.Fatalf("unexpected message to controller: %s", m.data)
	default:
	}
}

// hub drops a client (buffer full), the EID reconnects, then the unregister of the old connection arrives
func TestNoDoubleClose(t *testing.T) {
	h := newTestHub(t)
	a := client(h, "os::00040E-B", 0) // buffer 0: first send fails -> hub drops the client
	h.register <- a
	h.broadcast <- message{eid: a.eid, data: []byte("x")}
	b := client(h, a.eid, 4)
	h.register <- b
	h.unregister <- a // before: close(a.send) a second time -> panic, ws crashes
	h.broadcast <- message{eid: b.eid, data: []byte("y")}
	select {
	case m := <-b.send:
		if string(m.data) != "y" {
			t.Fatalf("%q", m.data)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("b not reachable")
	}
}

// ws-adapter restarted: connected agents are reported online again
func TestStatusResyncAfterControllerRestart(t *testing.T) {
	h := newTestHub(t)
	for _, e := range []string{"os::00040E-C1", "os::00040E-C2", "os::00040E-C3"} {
		h.register <- client(h, e, 4)
	}
	ctrl := client(h, ceid, 64)
	h.register <- ctrl
	got := map[string]string{}
	for i := 0; i < 3; i++ {
		s := recvStatus(t, ctrl)
		got[s.Eid] = s.Status
	}
	if len(got) != 3 || got["os::00040E-C2"] != ONLINE {
		t.Fatalf("%v", got)
	}
}

// agent leaves while no controller is connected: "offline" is reported after the controller connects
func TestOfflineReportedAfterControllerConnects(t *testing.T) {
	h := newTestHub(t)
	a := client(h, "os::00040E-D1", 4)
	h.register <- a
	h.unregister <- a
	ctrl := client(h, ceid, 64)
	h.register <- ctrl
	if s := recvStatus(t, ctrl); s.Eid != a.eid || s.Status != OFFLINE {
		t.Fatalf("%v", s)
	}
}
