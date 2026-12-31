package bridge

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"github.com/OktopUSP/oktopus/backend/services/mtp/ws-adapter/internal/natstoken"
	"log"
	"net"
	"reflect"
	"strings"
	"sync"

	"time"

	"github.com/OktopUSP/oktopus/backend/services/mtp/ws-adapter/internal/config"
	"github.com/OktopUSP/oktopus/backend/services/mtp/ws-adapter/internal/usp/usp_msg"
	"github.com/OktopUSP/oktopus/backend/services/mtp/ws-adapter/internal/usp/usp_record"
	"github.com/gorilla/websocket"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"
)

const (
	NATS_WS_SUBJECT_PREFIX         = "ws.usp.v1."
	NATS_WS_ADAPTER_SUBJECT_PREFIX = "ws-adapter.usp.v1."
	DEVICE_SUBJECT_PREFIX          = "device.usp.v1."

	// delay between two attempts to connect to the websocket server, doubled after each one
	WS_RETRY_MIN = 1 * time.Second
	WS_RETRY_MAX = 30 * time.Second

	WS_HANDSHAKE_TIMEOUT = 10 * time.Second
)

const (
	OFFLINE = iota
	ONLINE
)

type msgAnswer struct {
	Code int
	Msg  any
}

type deviceStatus struct {
	Eid    string
	Status string
}

type (
	Publisher func(string, []byte) error
	// Subscriber returns the function that ends the subscription
	Subscriber func(string, func(*nats.Msg)) (func() error, error)
)

// wsConn serializes the writes, a websocket.Conn supports only one concurrent writer
type wsConn struct {
	*websocket.Conn
	mu sync.Mutex
}

func (c *wsConn) write(data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.WriteMessage(websocket.BinaryMessage, data)
}

type Bridge struct {
	Pub            Publisher
	Sub            Subscriber
	Ws             config.Ws
	NewDeviceQueue map[string]string
	NewDevQMutex   *sync.Mutex
	kv             jetstream.KeyValue
	Ctx            context.Context
}

func NewBridge(p Publisher, s Subscriber, ctx context.Context, w config.Ws, kv jetstream.KeyValue) *Bridge {
	return &Bridge{
		Pub: p,
		Sub: s,
		Ws:  w,
		Ctx: ctx,
		kv:  kv,

		NewDeviceQueue: make(map[string]string),
		NewDevQMutex:   &sync.Mutex{},
	}
}

// StartBridge keeps a connection to the websocket server: whenever it cannot be established or is
// lost, for whatever reason, it connects and subscribes again.
func (b *Bridge) StartBridge(port string, tls bool) {

	go func(port string, tls bool) {
		retry := WS_RETRY_MIN
		for {
			connectedAt, err := b.connectAndServe(port, tls)

			// start over with short delays only after a connection that was stable for a while,
			// otherwise a server that accepts and closes right away would be hammered
			if !connectedAt.IsZero() && time.Since(connectedAt) > WS_RETRY_MAX {
				retry = WS_RETRY_MIN
			}
			log.Printf("websocket connection lost or not established: %v, next attempt in %s", err, retry)
			time.Sleep(retry)
			retry = nextRetry(retry)
		}
	}(port, tls)
}

// nextRetry doubles the delay between two connection attempts up to WS_RETRY_MAX
func nextRetry(d time.Duration) time.Duration {
	return min(2*d, WS_RETRY_MAX)
}

// connectAndServe connects to the websocket server, subscribes to the NATS subjects and handles the
// messages from the server until the connection is lost. It returns when the connection was
// established (zero if it was not) and why it ended.
func (b *Bridge) connectAndServe(port string, tls bool) (time.Time, error) {
	url, err := b.urlBuild(tls, port)
	if err != nil {
		return time.Time{}, err
	}
	// the query string contains the controller token, do not log it
	endpoint := strings.SplitN(url, "?", 2)[0]

	dialer := b.newDialer()
	conn, _, err := dialer.Dial(url, nil)
	if err != nil {
		return time.Time{}, fmt.Errorf("connect to %s: %w", endpoint, err)
	}
	defer conn.Close()
	connectedAt := time.Now()
	log.Println("Connected to WS endpoint--> ", endpoint)

	// requests sent over the previous connection are not answered anymore
	b.NewDevQMutex.Lock()
	clear(b.NewDeviceQueue)
	b.NewDevQMutex.Unlock()

	unsubscribe, err := b.subscribe(&wsConn{Conn: conn})
	defer unsubscribe()
	if err != nil {
		return connectedAt, err
	}

	for {
		msgType, wsMsg, err := conn.ReadMessage()
		if err != nil {
			return connectedAt, err
		}
		b.wsMsgHandler(msgType, wsMsg)
	}
}

func (b *Bridge) wsMsgHandler(msgType int, wsMsg []byte) {
	if msgType == websocket.TextMessage {
		b.statusMsgHandler(wsMsg)
		return
	}

	var record usp_record.Record
	err := proto.Unmarshal(wsMsg, &record)
	if err != nil {
		log.Println(err)
	}
	device := record.FromId

	noSessionRecord := &usp_record.Record_NoSessionContext{
		NoSessionContext: &usp_record.NoSessionContextRecord{},
	}
	if reflect.TypeOf(record.RecordType) == reflect.TypeOf(noSessionRecord) {
		// the NATS callback (*.info) writes to the map concurrently
		b.NewDevQMutex.Lock()
		_, isNew := b.NewDeviceQueue[device]
		b.NewDevQMutex.Unlock()
		if isNew {
			b.newDeviceMsgHandler(device, wsMsg)
			return
		}
		log.Println("Handle api request")
		var msg usp_msg.Msg
		err = proto.Unmarshal(record.GetNoSessionContext().Payload, &msg)
		if err != nil {
			log.Println(err)
			return
		}
		b.Pub(DEVICE_SUBJECT_PREFIX+natstoken.Encode(device)+".api", wsMsg)
	}
}

// subscribe forwards the messages for the agents to wc. The returned function ends the subscriptions
// and must be called once wc is no longer used, also if an error is returned.
func (b *Bridge) subscribe(wc *wsConn) (unsubscribe func(), err error) {

	var subs []func() error
	unsubscribe = func() {
		for _, unsub := range subs {
			if err := unsub(); err != nil {
				log.Printf("unsubscribe error: %q", err)
			}
		}
	}

	handlers := []struct {
		subject string
		handler func(*nats.Msg)
	}{
		{"*.info", func(msg *nats.Msg) { b.infoHandler(wc, msg) }},
		{"*.api", func(msg *nats.Msg) { b.apiHandler(wc, msg) }},
		{"rtt", b.rttHandler},
	}
	for _, h := range handlers {
		unsub, err := b.Sub(NATS_WS_ADAPTER_SUBJECT_PREFIX+h.subject, h.handler)
		if err != nil {
			return unsubscribe, fmt.Errorf("subscribe to %s: %w", h.subject, err)
		}
		subs = append(subs, unsub)
	}
	return unsubscribe, nil
}

func (b *Bridge) infoHandler(wc *wsConn, msg *nats.Msg) {

	log.Printf("Received message on info subject")

	subj := strings.Split(msg.Subject, ".")
	device := natstoken.Decode(subj[len(subj)-2])

	b.NewDevQMutex.Lock()
	b.NewDeviceQueue[device] = ""
	b.NewDevQMutex.Unlock()

	if err := wc.write(msg.Data); err != nil {
		log.Printf("send websocket msg error: %q", err)
	}
}

func (b *Bridge) apiHandler(wc *wsConn, msg *nats.Msg) {

	log.Printf("Received message on api subject")

	if err := wc.write(msg.Data); err != nil {
		log.Printf("send websocket msg error: %q", err)
	}
}

func (b *Bridge) rttHandler(msg *nats.Msg) {

	log.Printf("Received message on rtt subject")

	conn, err := net.Dial("tcp", b.Ws.Addr+b.Ws.Port)
	if err != nil {
		respondMsg(msg.Respond, 500, err.Error())
		return
	}
	defer conn.Close()

	info, err := tcpInfo(conn.(*net.TCPConn))
	if err != nil {
		respondMsg(msg.Respond, 500, err.Error())
		return
	}
	rtt := time.Duration(info.Rtt) * time.Microsecond

	respondMsg(msg.Respond, 200, rtt/1000)
}

func respondMsg(respond func(data []byte) error, code int, msgData any) {

	msg, err := json.Marshal(msgAnswer{
		Code: code,
		Msg:  msgData,
	})
	if err != nil {
		log.Printf("Failed to marshal message: %q", err)
		respond([]byte(err.Error()))
		return
	}

	respond([]byte(msg))
}

func (b *Bridge) newDeviceMsgHandler(device string, msg []byte) {
	log.Printf("New device %s response", device)
	b.Pub(NATS_WS_SUBJECT_PREFIX+natstoken.Encode(device)+".info", msg)

	b.NewDevQMutex.Lock()
	delete(b.NewDeviceQueue, device)
	b.NewDevQMutex.Unlock()
}

func (b *Bridge) statusMsgHandler(wsMsg []byte) {
	var deviceStatus deviceStatus
	err := json.Unmarshal(wsMsg, &deviceStatus)
	if err != nil {
		log.Println("Websockets Text Message is not about devices status")
		return
	}
	b.Pub(NATS_WS_SUBJECT_PREFIX+natstoken.Encode(deviceStatus.Eid)+".status", []byte(deviceStatus.Status))
}

func (b *Bridge) urlBuild(tls bool, port string) (string, error) {
	prefix := "ws://"
	if tls {
		prefix = "wss://"
	}

	wsUrl := prefix + b.Ws.Addr + port + b.Ws.Route

	if b.Ws.AuthEnable {
		token, err := b.kv.Get(b.Ctx, "oktopusController")
		if err != nil {
			return "", fmt.Errorf("get controller token: %w", err)
		}
		wsUrl = wsUrl + "?token=" + string(token.Value())
	}

	return wsUrl, nil
}

func (b *Bridge) newDialer() websocket.Dialer {
	return websocket.Dialer{
		HandshakeTimeout: WS_HANDSHAKE_TIMEOUT,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: b.Ws.SkipTlsVerify,
		},
	}
}

func tcpInfo(conn *net.TCPConn) (*unix.TCPInfo, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}

	var info *unix.TCPInfo
	ctrlErr := raw.Control(func(fd uintptr) {
		info, err = unix.GetsockoptTCPInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_INFO)
	})
	switch {
	case ctrlErr != nil:
		return nil, ctrlErr
	case err != nil:
		return nil, err
	}
	return info, nil
}
