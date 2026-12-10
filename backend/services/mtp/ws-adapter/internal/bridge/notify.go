package bridge

// USP Notify messages from agents (OperationComplete, ValueChange, Event, ObjectCreation,
// ObjectDeletion, OnBoardRequest).
//
// Every message from an agent used to be published on device.usp.v1.<eid>.api. The controller
// listens there only for the response to its currently running request and takes the first
// message that arrives, so a Notify was either lost or, worse, taken as the response to an
// unrelated request. Asynchronous commands (e.g. IPPing(), TraceRoute()) deliver their result
// only as Notify OperationComplete. Therefore:
//
//   - detect a Notify before the record reaches the response / new-device handling;
//   - if the agent asks for it (send_resp), answer with a NotifyResp;
//   - publish it on device.usp.v1.<eid>.notify instead of .api, so other consumers can
//     subscribe to it without interfering with requests.

import (
	"github.com/OktopUSP/oktopus/backend/services/mtp/ws-adapter/internal/usp/usp_msg"
	"github.com/OktopUSP/oktopus/backend/services/mtp/ws-adapter/internal/usp/usp_record"
	"google.golang.org/protobuf/proto"
)

// notifyOf returns the Msg and Notify of a record, or nil if the record is not a Notify.
func notifyOf(record *usp_record.Record) (*usp_msg.Msg, *usp_msg.Notify) {
	ns := record.GetNoSessionContext()
	if ns == nil {
		return nil, nil
	}
	var msg usp_msg.Msg
	if err := proto.Unmarshal(ns.GetPayload(), &msg); err != nil {
		return nil, nil
	}
	n := msg.GetBody().GetRequest().GetNotify()
	if n == nil {
		return nil, nil
	}
	return &msg, n
}

// notifyType returns the kind of notification, for logging.
func notifyType(n *usp_msg.Notify) string {
	switch n.GetNotification().(type) {
	case *usp_msg.Notify_OperComplete:
		return "OperationComplete"
	case *usp_msg.Notify_ValueChange_:
		return "ValueChange"
	case *usp_msg.Notify_Event_:
		return "Event"
	case *usp_msg.Notify_ObjCreation:
		return "ObjectCreation"
	case *usp_msg.Notify_ObjDeletion:
		return "ObjectDeletion"
	case *usp_msg.Notify_OnBoardReq:
		return "OnBoardRequest"
	}
	return "Unknown"
}

// notifyResp builds the NotifyResp record sent back to the agent:
// same msg_id and subscription_id, from/to swapped.
func notifyResp(record *usp_record.Record, msg *usp_msg.Msg, n *usp_msg.Notify) ([]byte, error) {
	resp := &usp_msg.Msg{
		Header: &usp_msg.Header{
			MsgId:   msg.GetHeader().GetMsgId(),
			MsgType: usp_msg.Header_NOTIFY_RESP,
		},
		Body: &usp_msg.Body{
			MsgBody: &usp_msg.Body_Response{
				Response: &usp_msg.Response{
					RespType: &usp_msg.Response_NotifyResp{
						NotifyResp: &usp_msg.NotifyResp{SubscriptionId: n.GetSubscriptionId()},
					},
				},
			},
		},
	}
	payload, err := proto.Marshal(resp)
	if err != nil {
		return nil, err
	}
	version := record.GetVersion()
	if version == "" {
		version = "1.0"
	}
	return proto.Marshal(&usp_record.Record{
		Version:         version,
		ToId:            record.GetFromId(),
		FromId:          record.GetToId(),
		PayloadSecurity: usp_record.Record_PLAINTEXT,
		RecordType: &usp_record.Record_NoSessionContext{
			NoSessionContext: &usp_record.NoSessionContextRecord{Payload: payload},
		},
	})
}
