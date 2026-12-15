package usp_handler

import (
	"testing"

	"github.com/OktopUSP/oktopus/backend/services/mtp/adapter/internal/db"
	"github.com/OktopUSP/oktopus/backend/services/mtp/adapter/internal/usp/usp_msg"
	"github.com/OktopUSP/oktopus/backend/services/mtp/adapter/internal/usp/usp_record"
	"google.golang.org/protobuf/proto"
)

// A device may reply with a partial USP Message that has a header but no
// body (e.g. truncated or incomplete firmware). The WS adapter forwards any
// NoSessionContext Record to the .info subject once the device is in its
// pending queue, so this reaches parseDeviceInfoMsg on the real path.
// The parser must ignore it instead of panicking.
func TestParseDeviceInfoMsgNilBody(t *testing.T) {
	msg := usp_msg.Msg{
		Header: &usp_msg.Header{MsgId: "test-msg", MsgType: usp_msg.Header_GET_RESP},
	}
	payload, err := proto.Marshal(&msg)
	if err != nil {
		t.Fatal(err)
	}

	record := usp_record.Record{
		Version: "1.2",
		FromId:  "device-1",
		RecordType: &usp_record.Record_NoSessionContext{
			NoSessionContext: &usp_record.NoSessionContextRecord{Payload: payload},
		},
	}
	data, err := proto.Marshal(&record)
	if err != nil {
		t.Fatal(err)
	}

	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("parseDeviceInfoMsg panicked on a USP Message with no Body: %v", r)
		}
	}()
	got := parseDeviceInfoMsg("device-1", "ws-adapter.usp.v1.device-1.info", data, db.WEBSOCKETS)
	if got.SN != "" {
		t.Fatalf("expected malformed message to be ignored, got device SN %q", got.SN)
	}
}
