package handler

import (
	"log"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/OktopUSP/oktopus/ws/internal/usp_record"
	"github.com/gorilla/mux"
	"github.com/gorilla/websocket"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"
)

const (
	// Time allowed to write a message to the peer.
	writeWait = 30 * time.Second

	// Time allowed to read the next pong message from the peer.
	// 60 s instead of 10 s. With 10 s and a ping every 9 s an agent had only ~1 s to answer a ping;
	// a CPE with a saturated uplink (bufferbloat, DOCSIS) was dropped right away and reconnected.
	// It also lowers the ping rate with 10 000 agents from ~1100/s to ~330/s.
	pongWait = 60 * time.Second

	// Send pings to peer with this period. Must be less than pongWait.
	pingPeriod = 30 * time.Second

	// Maximum message size allowed from peer.
	//maxMessageSize = 512

	// Websockets version of the protocol
	wsVersion = "13"

	// USP specification version
	uspVersion = "v1.usp"

	// send buffer of the controller connection (agents: 256)
	controllerSendBuffer = 16384
)

var (
	upgrader = websocket.Upgrader{
		ReadBufferSize:  1024,
		WriteBufferSize: 1024,
		CheckOrigin:     func(r *http.Request) bool { return true },
	}
)

// Client is a middleman between the websocket connection and the hub.
type Client struct {
	hub *Hub

	//Websockets client endpoint id, eid follows usp specification
	eid string

	// The websocket connection.
	conn *websocket.Conn

	// Buffered channel of outbound messages.
	send chan message

	// send was closed (only the hub closes it, exactly once)
	closed atomic.Bool
}

// readPump pumps messages from the websocket connection to the hub.
//
// The application runs readPump in a per-connection goroutine. The application
// ensures that there is at most one reader on a connection by executing all
// reads from this goroutine.
// cEID = controller endpoint id
func (c *Client) readPump(cEID string) {
	defer func() {
		c.hub.unregister <- c
		c.conn.Close()
	}()
	//c.conn.SetReadLimit(maxMessageSize)
	c.conn.SetReadDeadline(time.Now().Add(pongWait))
	c.conn.SetPongHandler(func(string) error { c.conn.SetReadDeadline(time.Now().Add(pongWait)); return nil })
	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) {
				log.Printf("error: %v", err)
			}
			break
		}
		message := constructMsg(cEID, c.eid, data)
		c.hub.broadcast <- message
	}
}

func constructMsg(eid string, from string, data []byte) message {
	if eid == "" {
		var record usp_record.Record
		err := proto.Unmarshal(data, &record)
		if err != nil {
			log.Println(err)
		}
		eid = record.ToId
	}
	return message{
		eid:     eid,
		from:    from,
		data:    data,
		msgType: websocket.BinaryMessage,
	}
}

// writePump pumps messages from the hub to the websocket connection.
//
// A goroutine running writePump is started for each connection. The
// application ensures that there is at most one writer to a connection by
// executing all writes from this goroutine.
func (c *Client) writePump() {
	ticker := time.NewTicker(pingPeriod)
	defer func() {
		ticker.Stop()
		c.conn.Close()
	}()
	for {
		select {
		case message, ok := <-c.send:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if !ok {
				// The hub closed the channel.
				log.Println("The hub closed the channel of", c.eid)
				c.conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}

			// One frame per message. The gorilla chat example appends queued messages to the current
			// frame separated by "\n", which is meant for text chat. With a buffered send channel several
			// messages are often queued under load: binary USP records and JSON status messages were glued
			// into one frame that the ws-adapter could not split again (lost responses -> REST 504/500,
			// lost "online" status).
			if err := c.conn.WriteMessage(message.msgType, message.data); err != nil {
				return
			}
		case <-ticker.C:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

// Handle USP Controller events
func ServeController(
	w http.ResponseWriter,
	r *http.Request,
	cEID string,
	authEnable bool,
	kv jetstream.KeyValue,
) {
	if authEnable {
		entry, err := kv.Get(r.Context(), cEID)
		if err != nil {
			if err == jetstream.ErrKeyNotFound {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			log.Println("Nats kv error:", err)
			w.Write([]byte("Nats kv error:" + err.Error()))
			return
		}
		recv_token := r.URL.Query().Get("token")
		if recv_token != string(entry.Value()) {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte("Unauthorized"))
			return
		}
	}

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Println(err)
		return
	}

	// Large buffer for the controller: status and responses of all agents go through it; when it
	// is full the hub disconnects the controller and the whole USP path is down until it reconnects.
	client := &Client{hub: hub, eid: cEID, conn: conn, send: make(chan message, controllerSendBuffer)}
	client.hub.register <- client

	go client.writePump()
	go client.readPump("")
}

// Handle USP Agent events, cEID = controller endpoint id
func ServeAgent(
	w http.ResponseWriter,
	r *http.Request,
	cEID string,
	kv jetstream.KeyValue,
	authEnable bool,
) {

	header := http.Header{
		"Sec-Websocket-Protocol": {uspVersion},
		"Sec-Websocket-Version":  {wsVersion},
	}

	deviceid := r.URL.Query().Get("eid")
	if deviceid == "" {
		w.WriteHeader(http.StatusBadRequest)
		log.Println("Device id not found")
		w.Write([]byte("Device id not found"))
		return
	}

	if authEnable {
		entry, err := kv.Get(r.Context(), deviceid)
		if err != nil {
			if err == jetstream.ErrKeyNotFound {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			log.Println("Nats kv error:", err)
			w.Write([]byte("Nats kv error:" + err.Error()))
			return
		}

		if mux.Vars(r)["passwd"] != string(entry.Value()) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	}

	conn, err := upgrader.Upgrade(w, r, header)
	if err != nil {
		log.Println(err)
		return
	}

	client := &Client{hub: hub, eid: deviceid, conn: conn, send: make(chan message, 256)}
	client.hub.register <- client

	// Allow collection of memory referenced by the caller by doing all work in
	// new goroutines.
	go client.writePump()
	go client.readPump(cEID)
}

/*
   sec-websocket-extensions where deprecated at USP version 1.3
   https://usp.technology/specification/index.htm#r-ws.10a
   That is why the function below is commented
*/
/*
func extractDeviceId(header http.Header) string {
	Header must be like that: bbf-usp-protocol; eid="<endpoint-id>" <endpoint-id> is the same ar the record.FromId/record.ToId
	log.Println("Header sec-websocket-extensions:", header.Get("sec-websocket-extensions"))
	wsHeaderExtension := header.Get("sec-websocket-extensions")

	Split the input string by double quotes
	deviceid := strings.Split(wsHeaderExtension, "\"")
	if len(deviceid) < 2 {
		return ""
	}
	return deviceid[1]
}*/
