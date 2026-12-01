package models

import (
	"time"
)

type STask struct {
	SBase
	Name    string        `json:"name,omitempty"`
	Workdir string        `json:"workdir,omitempty"` // 工作路径(相对路径)
	Timeout time.Duration `json:"timeout,omitempty"`
	Cleanup bool          `json:"cleanup,omitempty"` // 任务结束后是否清理工作目录,默认保留
	STaskUpdate
}

// STaskUpdate holds the mutable task columns. Update writes only the fields
// that are set: a non-empty Message and non-nil pointers.
type STaskUpdate struct {
	Message  string     `json:"message,omitempty"`
	State    *State     `json:"state,omitempty"`
	OldState *State     `json:"old_state,omitempty"`
	STime    *time.Time `json:"s_time,omitempty"`
	ETime    *time.Time `json:"e_time,omitempty"`
}

func (t *STaskUpdate) STimeStr() string {
	if t.STime == nil || t.STime.IsZero() {
		return ""
	}
	return t.STime.Format(time.RFC3339)
}

func (t *STaskUpdate) ETimeStr() string {
	if t.ETime == nil || t.ETime.IsZero() {
		return ""
	}
	return t.ETime.Format(time.RFC3339)
}

type STasks []*STask

func (t STasks) Len() int {
	return len(t)
}

func (t STasks) Less(i, j int) bool {
	if t[i].STime == nil || t[j].STime == nil {
		return t[i].Name < t[j].Name
	}
	iTime := t[i].STime.Nanosecond()
	jTime := t[j].STime.Nanosecond()
	return iTime < jTime
}

func (t STasks) Swap(i, j int) {
	t[i], t[j] = t[j], t[i]
}
