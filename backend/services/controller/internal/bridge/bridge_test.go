package bridge

import (
	"testing"

	"github.com/leandrofars/oktopus/internal/usp/usp_msg"
	"github.com/leandrofars/oktopus/internal/usp/usp_record"
	"google.golang.org/protobuf/proto"
)

// responses are matched by msg_id
func TestUspMsgId(t *testing.T) {
	payload, _ := proto.Marshal(&usp_msg.Msg{Header: &usp_msg.Header{MsgId: "abc-1", MsgType: usp_msg.Header_GET}})
	rec, _ := proto.Marshal(&usp_record.Record{Version: "1.3", ToId: "os::00040E-X", FromId: "oktopusController",
		RecordType: &usp_record.Record_NoSessionContext{NoSessionContext: &usp_record.NoSessionContextRecord{Payload: payload}}})
	if got := uspMsgId(rec); got != "abc-1" {
		t.Fatalf("msg_id %q", got)
	}
	if got := uspMsgId([]byte{0xff, 0x01}); got != "" {
		t.Fatalf("broken data: %q", got)
	}
}
