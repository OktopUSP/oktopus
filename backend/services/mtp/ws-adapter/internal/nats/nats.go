package nats

import (
	"log"
	"strings"
	"time"

	"github.com/OktopUSP/oktopus/backend/services/mtp/ws-adapter/internal/config"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	// subjects of the "ws" stream (agent status/info for the adapter service)
	JETSTREAM_SUBJECT_PREFIX = "ws."

	STREAM_NAME        = "ws"
	BUCKET_NAME        = "devices-auth"
	BUCKET_DESCRIPTION = "Devices authentication"
)

func StartNatsClient(c config.Nats) (
	jetstream.KeyValue,
	func(string, []byte) error,
	func(string, func(*nats.Msg)) error,
) {

	var (
		nc  *nats.Conn
		err error
	)

	opts := defineOptions(c)

	log.Printf("Connecting to NATS server %s", c.Url)

	for {
		nc, err = nats.Connect(c.Url, opts...)
		if err != nil {
			time.Sleep(5 * time.Second)
			continue
		}
		break
	}
	log.Printf("Successfully connected to NATS server %s", c.Url)

	js, err := jetstream.New(nc)
	if err != nil {
		log.Fatalf("Failed to create JetStream client: %v", err)
	}

	kv, err := js.CreateOrUpdateKeyValue(c.Ctx, jetstream.KeyValueConfig{
		Bucket:      BUCKET_NAME,
		Description: BUCKET_DESCRIPTION,
	})
	if err != nil {
		log.Fatalf("Failed to create KeyValue store: %v", err)
	}

	return kv, publisher(nc, js), subscriber(nc)
}

func subscriber(nc *nats.Conn) func(string, func(*nats.Msg)) error {
	return func(subject string, handler func(*nats.Msg)) error {
		_, err := nc.Subscribe(subject, handler)
		if err != nil {
			log.Printf("error to subscribe to subject %s error: %q", subject, err)
		}
		return err
	}
}

// Only subjects that belong to a JetStream stream (ws.usp.v1.* -> stream "ws", created by the adapter
// service) are published via JetStream. Responses (device.usp.v1.<eid>.api) and Notify (.notify) are not
// captured by any stream: PublishAsync waited for an ack that never comes (the controller listens with a
// plain subscription, so there is no "no responders" either). After 4000 outstanding acks every further
// publish blocked for 200 ms and failed ("stalled with too many outstanding async published messages"):
// REST responses were lost (504), the read loop no longer got to answer pings and the ws server
// disconnected the adapter.
func publisher(nc *nats.Conn, js jetstream.JetStream) func(string, []byte) error {
	return func(subject string, payload []byte) error {
		var err error
		if strings.HasPrefix(subject, JETSTREAM_SUBJECT_PREFIX) {
			_, err = js.PublishAsync(subject, payload)
		} else {
			err = nc.Publish(subject, payload)
		}
		if err != nil {
			log.Printf("error to send nats message on %s: %q", subject, err)
		}
		return err
	}
}

func defineOptions(c config.Nats) []nats.Option {
	var opts []nats.Option

	opts = append(opts, nats.Name(c.Name))
	opts = append(opts, nats.MaxReconnects(-1))
	opts = append(opts, nats.ReconnectWait(5*time.Second))
	opts = append(opts, nats.DisconnectErrHandler(func(nc *nats.Conn, err error) {
		log.Printf("Got disconnected! Reason: %q\n", err)
	}))
	opts = append(opts, nats.ReconnectHandler(func(nc *nats.Conn) {
		log.Printf("Got reconnected to %v!\n", nc.ConnectedUrl())
	}))
	opts = append(opts, nats.ClosedHandler(func(nc *nats.Conn) {
		log.Printf("Connection closed. Reason: %q\n", nc.LastError())
	}))
	if c.EnableTls {
		log.Printf("Load certificates: %s and %s\n", c.Cert.CertFile, c.Cert.KeyFile)
		opts = append(opts, nats.RootCAs(c.Cert.CaFile))
		opts = append(opts, nats.ClientCert(c.Cert.CertFile, c.Cert.KeyFile))
	}

	return opts
}
