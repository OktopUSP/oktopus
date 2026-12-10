package bridge

import (
	"context"
	"crypto/tls"
	"encoding/json"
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
	WS_CONNECTION_RETRY            = 10 * time.Second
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
	Publisher  func(string, []byte) error
	Subscriber func(string, func(*nats.Msg)) error
)

type Bridge struct {
	Pub            Publisher
	Sub            Subscriber
	Ws             config.Ws
	NewDeviceQueue map[string]string
	NewDevQMutex   *sync.Mutex
	kv             jetstream.KeyValue
	Ctx            context.Context
	// serializes writes to the WebSocket (gorilla/websocket does not allow concurrent writers)
	wsMu sync.Mutex
}

func NewBridge(p Publisher, s Subscriber, ctx context.Context, w config.Ws, kv jetstream.KeyValue) *Bridge {
	return &Bridge{
		Pub: p,
		Sub: s,
		Ws:  w,
		Ctx: ctx,
		kv:  kv,
		// create these here instead of in subscribe(): the read loop starts concurrently with
		// subscribe() and could otherwise access a nil map / nil mutex.
		NewDeviceQueue: make(map[string]string),
		NewDevQMutex:   &sync.Mutex{},
	}
}

func (b *Bridge) StartBridge(port string, tls bool) {

	go func(port string, tls bool) {
		for {
			url := b.urlBuild(tls, port)
			dialer := b.newDialer()
			wc, _, err := dialer.Dial(url, nil)
			if err != nil {
				log.Printf("Error to connect to %s, err: %s", strings.SplitN(url, "?", 2)[0], err)
				time.Sleep(WS_CONNECTION_RETRY)
				continue
			}
			// do not log the controller token from the query string
			log.Println("Connected to WS endpoint--> ", strings.SplitN(url, "?", 2)[0])
			go b.subscribe(wc)
			go func(wc *websocket.Conn) {
				for {
					msgType, wsMsg, err := wc.ReadMessage()
					if err != nil {
						// Connection to the WS server lost (including a close without status code, 1005):
						// exit cleanly and let the container restart policy start the adapter again
						// (reconnect + resubscribe). Before, the adapter stayed disconnected on 1005.
						log.Fatalf("websocket getrennt, Neustart: %v", err)
					}
					if msgType == websocket.TextMessage {
						b.statusMsgHandler(wsMsg)
						continue
					}

					var record usp_record.Record
					err = proto.Unmarshal(wsMsg, &record)
					if err != nil {
						log.Println(err)
					}
					device := record.FromId

					noSessionRecord := &usp_record.Record_NoSessionContext{
						NoSessionContext: &usp_record.NoSessionContextRecord{},
					}
					if reflect.TypeOf(record.RecordType) == reflect.TypeOf(noSessionRecord) {
						// A Notify (e.g. OperationComplete of an asynchronous command) is not a response to a
						// controller request: do not publish it on .api, see notify.go
						if msg, n := notifyOf(&record); n != nil {
							b.notifyHandler(wc, &record, msg, n, wsMsg)
							continue
						}
						// read the map only under the mutex: the NATS callback (*.info) writes to it
						// concurrently; unprotected, Go aborts with "concurrent map read and map write".
						b.NewDevQMutex.Lock()
						_, isNew := b.NewDeviceQueue[device]
						b.NewDevQMutex.Unlock()
						if isNew {
							b.newDeviceMsgHandler(wc, device, wsMsg)
							continue
						}
						log.Println("Handle api request")
						var msg usp_msg.Msg
						err = proto.Unmarshal(record.GetNoSessionContext().Payload, &msg)
						if err != nil {
							log.Println(err)
							continue
						}
						b.Pub(DEVICE_SUBJECT_PREFIX+natstoken.Encode(device)+".api", wsMsg)
						continue
					}

				}
			}(wc)
			break
		}
	}(port, tls)
}

func (b *Bridge) subscribe(wc *websocket.Conn) {

	b.Sub(NATS_WS_ADAPTER_SUBJECT_PREFIX+"*.info", func(msg *nats.Msg) {

		log.Printf("Received message on info subject")

		subj := strings.Split(msg.Subject, ".")
		device := natstoken.Decode(subj[len(subj)-2])

		b.NewDevQMutex.Lock()
		b.NewDeviceQueue[device] = ""
		b.NewDevQMutex.Unlock()

		err := b.writeWs(wc, msg.Data)
		if err != nil {
			log.Printf("send websocket msg error: %q", err)
			return
		}
	})

	b.Sub(NATS_WS_ADAPTER_SUBJECT_PREFIX+"*.api", func(msg *nats.Msg) {

		log.Printf("Received message on api subject")

		err := b.writeWs(wc, msg.Data)
		if err != nil {
			log.Printf("send websocket msg error: %q", err)
			return
		}
	})

	b.Sub(NATS_WS_ADAPTER_SUBJECT_PREFIX+"rtt", func(msg *nats.Msg) {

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

	})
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

// writeWs serializes writes to the WebSocket (NATS callbacks and NotifyResp run concurrently)
func (b *Bridge) writeWs(wc *websocket.Conn, data []byte) error {
	b.wsMu.Lock()
	defer b.wsMu.Unlock()
	return wc.WriteMessage(websocket.BinaryMessage, data)
}

// notifyHandler answers with a NotifyResp if requested and publishes the Notify on device.usp.v1.<eid>.notify
func (b *Bridge) notifyHandler(wc *websocket.Conn, record *usp_record.Record, msg *usp_msg.Msg, n *usp_msg.Notify, wsMsg []byte) {
	device := record.FromId
	log.Printf("Notify %s from %s (subscription %q, send_resp=%t)", notifyType(n), device, n.GetSubscriptionId(), n.GetSendResp())

	if n.GetSendResp() {
		resp, err := notifyResp(record, msg, n)
		if err != nil {
			log.Printf("could not build NotifyResp for %s: %v", device, err)
		} else if err := b.writeWs(wc, resp); err != nil {
			log.Printf("could not send NotifyResp to %s: %v", device, err)
		}
	}

	if err := b.Pub(DEVICE_SUBJECT_PREFIX+natstoken.Encode(device)+".notify", wsMsg); err != nil {
		log.Printf("could not publish Notify from %s on NATS: %v", device, err)
	}
}

func (b *Bridge) newDeviceMsgHandler(wc *websocket.Conn, device string, msg []byte) {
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

func (b *Bridge) urlBuild(tls bool, port string) string {
	prefix := "ws://"
	if tls {
		prefix = "wss://"
	}

	wsUrl := prefix + b.Ws.Addr + port + b.Ws.Route

	token, _ := b.kv.Get(b.Ctx, "oktopusController")

	if b.Ws.AuthEnable {
		wsUrl = wsUrl + "?token=" + string(token.Value())
	}

	return wsUrl
}

func (b *Bridge) newDialer() websocket.Dialer {
	return websocket.Dialer{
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
