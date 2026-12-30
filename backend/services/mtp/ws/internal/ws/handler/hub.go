package handler

import (
	"encoding/json"
	"log"
	"time"

	"github.com/gorilla/websocket"
)

// Keeps the content and the destination of a websockets message
type message struct {
	// Websockets client endpoint id, eid follows usp specification.
	// This field is needed for us to know which agent or controller
	// the message is intended to be delivered to.
	eid     string
	data    []byte
	msgType int
	from    string
}

// Hub maintains the set of active clients and broadcasts messages to the
// clients.
type Hub struct {
	// Registered clients.
	clients map[string]*Client

	// Inbound messages from the clients.
	broadcast chan message

	// Register requests from the clients.
	register chan *Client

	// Unregister requests from clients.
	unregister chan *Client

	// status resync after the controller (re)connects
	resync chan resyncReq

	// agents that disconnected while no controller was connected (report "offline" later)
	missedOffline map[string]struct{}
}

// report "online" for a device again to a specific controller
type resyncReq struct {
	eid    string
	status string
	ctrl   *Client
}

const (
	OFFLINE = "0"
	ONLINE  = "1"
)

type deviceStatus struct {
	Eid    string
	Status string
}

// Global hub instance
var hub *Hub

// Controller Endpoint ID
var ceid string

func InitHandlers(eid string) {
	ceid = eid
	log.Println("New hub, Controller eid:", ceid)
	hub = newHub()
	hub.run()
}

func newHub() *Hub {
	return &Hub{
		broadcast:  make(chan message),
		register:   make(chan *Client),
		unregister: make(chan *Client),
		clients:    make(map[string]*Client),
		resync:     make(chan resyncReq),

		missedOffline: make(map[string]struct{}),
	}
}

func (h *Hub) run() {
	for {
		select {
		case client := <-h.register:
			// Same EID already connected (CPE with a new WAN IP while the old TCP connection is still open,
			// or the ws-adapter restarted): close the old connection. Before, it was only overwritten in the
			// map, and its later unregister removed the NEW connection.
			if old, ok := h.clients[client.eid]; ok && old != client {
				log.Printf("EID %s reconnected, closing the old connection", client.eid)
				h.drop(old)
			}
			// register new eid
			h.clients[client.eid] = client
			if client.eid != ceid {
				log.Printf("New device connected: %s", client.eid)
				h.status(client.eid, ONLINE)
			} else {
				log.Printf("New controller connected: %s", client.eid)
				// Status messages sent while no controller was connected are lost (the hub drops them).
				// So report "online" again for all connected agents, and "offline" for agents that left
				// while no controller was connected.
				reqs := make([]resyncReq, 0, len(h.clients)+len(h.missedOffline))
				for eid := range h.clients {
					if eid != ceid {
						reqs = append(reqs, resyncReq{eid: eid, status: ONLINE, ctrl: client})
					}
				}
				for eid := range h.missedOffline {
					if _, ok := h.clients[eid]; !ok {
						reqs = append(reqs, resyncReq{eid: eid, status: OFFLINE, ctrl: client})
					}
				}
				h.missedOffline = make(map[string]struct{})
				if len(reqs) > 0 {
					log.Printf("status resync: %d messages to the controller", len(reqs))
					go h.feedResync(client, reqs)
				}
			}

		case client := <-h.unregister:
			// Only unregister if exactly this connection is still registered. Otherwise (EID reconnected
			// meanwhile, or the hub already dropped the client) remove nothing, do not close twice (panic)
			// and do not report a wrong "offline".
			if cur, ok := h.clients[client.eid]; ok && cur == client {
				h.drop(client)
				log.Println("Disconnected client", client.eid)
				if client.eid != ceid {
					h.status(client.eid, OFFLINE)
				}
			} else {
				log.Println("Disconnected stale connection of", client.eid)
			}

		case r := <-h.resync:
			if h.clients[ceid] != r.ctrl {
				continue // controller reconnected meanwhile: its own resync is running
			}
			_, connected := h.clients[r.eid]
			if (r.status == ONLINE) == connected { // only if still true
				h.status(r.eid, r.status)
			}

		case message := <-h.broadcast:
			// verify if eid exists
			if c, ok := h.clients[message.eid]; ok {
				h.send(c, message)
			} else {
				log.Printf("Message receiver not found: %s", message.eid)
			}
		}
	}
}

// status reports online/offline of an agent to the controller
func (h *Hub) status(eid, status string) {
	c, ok := h.clients[ceid]
	if !ok {
		// no controller: the resync on the next connect reports online; remember offline
		if status == OFFLINE {
			h.missedOffline[eid] = struct{}{}
		} else {
			delete(h.missedOffline, eid)
		}
		return
	}
	data, _ := json.Marshal(deviceStatus{eid, status})
	h.send(c, message{from: "WS server", eid: ceid, data: data, msgType: websocket.TextMessage})
}

// send does not block; if the buffer is full the receiver is disconnected
func (h *Hub) send(c *Client, msg message) {
	select {
	case c.send <- msg:
	default:
		log.Printf("Failed to send a message to %s, disconnecting client...", c.eid)
		h.drop(c)
		if c.eid != ceid {
			h.status(c.eid, OFFLINE)
		}
	}
}

// drop unregisters a client and closes its send channel exactly once (writePump then closes the connection)
func (h *Hub) drop(c *Client) {
	if cur, ok := h.clients[c.eid]; ok && cur == c {
		delete(h.clients, c.eid)
	}
	if c.closed.CompareAndSwap(false, true) {
		close(c.send)
	}
}

// feedResync feeds the status resync throttled (controller buffer at most half full)
func (h *Hub) feedResync(ctrl *Client, reqs []resyncReq) {
	t := time.Now()
	for _, r := range reqs {
		for len(ctrl.send) > cap(ctrl.send)/2 {
			if ctrl.closed.Load() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		if ctrl.closed.Load() {
			return
		}
		h.resync <- r
	}
	log.Printf("status resync done: %d messages in %s", len(reqs), time.Since(t).Round(time.Millisecond))
}
