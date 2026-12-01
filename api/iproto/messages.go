package iproto

import (
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"strings"
	"uuid"
)

// TaskSubmission identifies the persisted run to enqueue for execution.
type TaskSubmission struct {
	Name string
	ID   uuid.UUID
}

// TaskControl targets a specific run, not a replacement task with the same name.
type TaskControl struct {
	Name     string
	ID       uuid.UUID
	Step     string
	Action   string
	Duration string
}

// ApprovalRequest identifies one invocation, not just a task or step name.
type ApprovalRequest struct {
	ID       string `json:"id"`
	TaskName string `json:"task_name"`
	StepName string `json:"step_name"`
}

// ApprovalCreate is the body sent to the external approval platform. Besides
// the invocation identity it tells the platform where and how to report the
// decision: POST/PUT Callback.URL with a Callback of kind CallbackKindApproval.
// Its payload is an ApprovalDecision with the same identity and one of the
// configured statuses.
type ApprovalCreate struct {
	ApprovalRequest
	Callback ApprovalCallbackConfig `json:"callback"`
}

type ApprovalDecision struct {
	ApprovalRequest
	Status string `json:"status"`
}

// Callback is the common wire envelope for HTTP callbacks. Payload is kept as
// raw JSON so each callback type can define and validate its own schema.
type Callback struct {
	Kind    string         `json:"kind"`
	Payload jsontext.Value `json:"payload"`
}

const CallbackKindApproval = "approval"

// DecodeCallback validates the common callback envelope. Type-specific
// validation is performed by the registered callback handler.
func DecodeCallback(data []byte) (Callback, error) {
	var callback Callback
	if err := json.Unmarshal(data, &callback, json.RejectUnknownMembers(true)); err != nil {
		return callback, err
	}
	if strings.TrimSpace(callback.Kind) == "" {
		return callback, errors.New("callback requires kind")
	}
	if len(callback.Payload) == 0 || callback.Payload.Kind() == jsontext.KindNull {
		return callback, errors.New("callback requires a non-null payload")
	}
	return callback, nil
}

func DecodeApproval(data []byte) (ApprovalDecision, error) {
	var message ApprovalDecision
	if err := json.Unmarshal(data, &message, json.RejectUnknownMembers(true)); err != nil {
		return message, err
	}
	if len(message.ID) != 32 || message.TaskName == "" || message.StepName == "" || message.Status == "" {
		return message, errors.New("approval decision requires id, task_name, step_name and status")
	}
	if _, err := hex.DecodeString(message.ID); err != nil {
		return message, err
	}
	return message, nil
}

type WorkerPoolMessage struct {
	Size int `json:"size"`
}

func (m WorkerPoolMessage) Validate() error {
	if m.Size < 1 || m.Size > 150 {
		return errors.New("size must be an integer between 1 and 150")
	}
	return nil
}

// WorkerPoolSizeQuery requests the currently applied pool size.
type WorkerPoolSizeQuery struct{}
