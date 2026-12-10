package bridge

import (
	"testing"

	"github.com/OktopUSP/oktopus/backend/services/mtp/ws-adapter/internal/usp/usp_msg"
	"github.com/OktopUSP/oktopus/backend/services/mtp/ws-adapter/internal/usp/usp_record"
	"google.golang.org/protobuf/proto"
)

const (
	agentId      = "os::000000-TEST000001"
	controllerId = "oktopusController"
)

func record(t *testing.T, msg *usp_msg.Msg) *usp_record.Record {
	t.Helper()
	payload, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	return &usp_record.Record{
		Version: "1.3", ToId: controllerId, FromId: agentId,
		RecordType: &usp_record.Record_NoSessionContext{NoSessionContext: &usp_record.NoSessionContextRecord{Payload: payload}},
	}
}

func operComplete(sendResp bool) *usp_msg.Msg {
	return &usp_msg.Msg{
		Header: &usp_msg.Header{MsgId: "notify-42", MsgType: usp_msg.Header_NOTIFY},
		Body: &usp_msg.Body{MsgBody: &usp_msg.Body_Request{Request: &usp_msg.Request{ReqType: &usp_msg.Request_Notify{Notify: &usp_msg.Notify{
			SubscriptionId: "sub-7",
			SendResp:       sendResp,
			Notification: &usp_msg.Notify_OperComplete{OperComplete: &usp_msg.Notify_OperationComplete{
				ObjPath:     "Device.IP.Diagnostics.",
				CommandName: "IPPing()",
				CommandKey:  "key-abc",
				OperationResp: &usp_msg.Notify_OperationComplete_ReqOutputArgs{ReqOutputArgs: &usp_msg.Notify_OperationComplete_OutputArgs{
					OutputArgs: map[string]string{"Result": "1;2;3"},
				}},
			}},
		}}}}},
	}
}

func TestNotifyDetection(t *testing.T) {
	msg, n := notifyOf(record(t, operComplete(false)))
	if n == nil || msg == nil {
		t.Fatal("Notify not detected")
	}
	if got := notifyType(n); got != "OperationComplete" {
		t.Fatalf("type %q", got)
	}

	// a response to a controller request is not a Notify
	getResp := &usp_msg.Msg{
		Header: &usp_msg.Header{MsgId: "x", MsgType: usp_msg.Header_GET_RESP},
		Body:   &usp_msg.Body{MsgBody: &usp_msg.Body_Response{Response: &usp_msg.Response{RespType: &usp_msg.Response_GetResp{GetResp: &usp_msg.GetResp{}}}}},
	}
	if _, n := notifyOf(record(t, getResp)); n != nil {
		t.Fatal("GetResp detected as Notify")
	}
	// broken payload
	bad := &usp_record.Record{RecordType: &usp_record.Record_NoSessionContext{NoSessionContext: &usp_record.NoSessionContextRecord{Payload: []byte{0xff, 0x01}}}}
	if _, n := notifyOf(bad); n != nil {
		t.Fatal("broken payload detected as Notify")
	}

	vc := &usp_msg.Notify{Notification: &usp_msg.Notify_ValueChange_{ValueChange: &usp_msg.Notify_ValueChange{}}}
	if got := notifyType(vc); got != "ValueChange" {
		t.Fatalf("type %q", got)
	}
}

func TestNotifyResp(t *testing.T) {
	rec := record(t, operComplete(true))
	msg, n := notifyOf(rec)
	data, err := notifyResp(rec, msg, n)
	if err != nil {
		t.Fatal(err)
	}
	var out usp_record.Record
	if err := proto.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	if out.ToId != agentId || out.FromId != controllerId || out.Version != "1.3" {
		t.Fatalf("record wrongly addressed: %v", &out)
	}
	var m usp_msg.Msg
	if err := proto.Unmarshal(out.GetNoSessionContext().GetPayload(), &m); err != nil {
		t.Fatal(err)
	}
	if m.GetHeader().GetMsgId() != "notify-42" || m.GetHeader().GetMsgType() != usp_msg.Header_NOTIFY_RESP {
		t.Fatalf("wrong header: %v", m.GetHeader())
	}
	if m.GetBody().GetResponse().GetNotifyResp().GetSubscriptionId() != "sub-7" {
		t.Fatal("subscription_id missing")
	}
}
