package bridge

import (
	"net/url"
	"testing"

	"github.com/eclipse/paho.golang/paho"
)

const apiResp = "oktopus/usp/v1/api/dev-1"

func TestApiRequestTopicDefaultsToMqtt5(t *testing.T) {
	b := &Bridge{}
	if got := b.apiRequestTopic("dev-1", apiResp); got != "oktopus/usp/v1/agent/dev-1" {
		t.Fatalf("got %q", got)
	}
}

func TestApiRequestTopicAddsReplyToForMqtt311Agent(t *testing.T) {
	b := &Bridge{}
	b.trackProtocolVersion(&paho.Publish{
		Topic: "oktopus/usp/v1/controller/reply-to=" + url.QueryEscape("oktopus/usp/v1/agent/dev-1"),
	})

	want := "oktopus/usp/v1/agent/dev-1/reply-to=" + url.QueryEscape(apiResp)
	if got := b.apiRequestTopic("dev-1", apiResp); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestApiRequestTopicForgetsMqtt311WhenAgentSwitchesToMqtt5(t *testing.T) {
	b := &Bridge{}
	b.trackProtocolVersion(&paho.Publish{
		Topic: "oktopus/usp/v1/controller/reply-to=" + url.QueryEscape("oktopus/usp/v1/agent/dev-1"),
	})
	b.trackProtocolVersion(&paho.Publish{
		Topic:      "oktopus/usp/v1/controller",
		Properties: &paho.PublishProperties{ResponseTopic: "oktopus/usp/v1/agent/dev-1"},
	})

	if got := b.apiRequestTopic("dev-1", apiResp); got != "oktopus/usp/v1/agent/dev-1" {
		t.Fatalf("got %q", got)
	}
}

func TestResolveDeviceFromTopic(t *testing.T) {
	cases := map[string]string{
		"oktopus/usp/v1/api/dev-1": "dev-1",
		"oktopus/usp/v1/api/dev-1/reply-to=" + url.QueryEscape("oktopus/usp/v1/agent/dev-1"): "dev-1",
	}
	for topic, want := range cases {
		if got := resolveDeviceFromTopic(topic); got != want {
			t.Errorf("resolveDeviceFromTopic(%q) = %q, want %q", topic, got, want)
		}
	}
}

func TestGetDeviceFromSubjectDecodesDottedEndpointID(t *testing.T) {
	subject := NATS_MQTT_ADAPTER_SUBJECT_PREFIX + "os::000F94-AM%2ETEST123.api"
	if got := getDeviceFromSubject(subject); got != "os::000F94-AM.TEST123" {
		t.Fatalf("got %q", got)
	}
}
