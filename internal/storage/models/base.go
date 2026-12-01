package models

import (
	"time"
	"uuid"
)

type State int

const (
	StateStopped State = iota // 成功
	StateRunning              // 运行
	StateFailed               // 失败
	StateUnknown              // 未知
	StatePending              // 等待
	StatePaused               // 挂起
	StateSkipped              // 跳过
	StateAll     State = -1
)

// OrUnknown returns the pointed-to state, or StateUnknown if s is nil.
func (s *State) OrUnknown() State {
	if s == nil {
		return StateUnknown
	}
	return *s
}

var StateMap = map[State]string{
	StateStopped: "stopped",
	StateRunning: "running",
	StateFailed:  "failed",
	StateUnknown: "unknown",
	StatePending: "pending",
	StatePaused:  "paused",
	StateSkipped: "skipped",
}

// SBase carries the columns shared by every table. The storage layer fills ID
// (a time-ordered UUIDv7) and both timestamps on insert.
type SBase struct {
	ID        uuid.UUID `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type SEnvs []*SEnv

type SEnv struct {
	Name   string `json:"name,omitempty"`
	Value  string `json:"value,omitempty"`
	Secret bool   `json:"secret,omitzero"`
}
