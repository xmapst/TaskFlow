package models

import (
	"time"
	"uuid"

	"github.com/xmapst/taskflow/api"
	"github.com/xmapst/taskflow/api/iproto"
)

type SStep struct {
	SBase
	TaskID      uuid.UUID                      `json:"task_id"`
	Name        string                         `json:"name,omitempty"`
	Desc        string                         `json:"desc,omitempty"`
	Kind        string                         `json:"kind,omitempty"`
	Content     string                         `json:"content,omitempty"`
	Options     JSON                           `json:"options"`      // 执行器私有参数
	Routing     JSONType[*iproto.SStepRouting] `json:"routing"`      // DAG依赖边、汇合策略与成功标签
	RetryPolicy JSONType[*iproto.SRetryPolicy] `json:"retry_policy"` // 重试策略
	Timeout     time.Duration                  `json:"timeout,omitempty"`
	SStepUpdate
}

// SStepUpdate holds the mutable step columns. Update writes only the fields
// that are set: a non-empty Message and non-nil pointers.
type SStepUpdate struct {
	Message  string        `json:"message,omitempty"`
	State    *State        `json:"state,omitempty"`
	OldState *State        `json:"old_state,omitempty"`
	Code     *api.ExecCode `json:"code,omitempty"`
	STime    *time.Time    `json:"s_time,omitempty"`
	ETime    *time.Time    `json:"e_time,omitempty"`
}

func (s *SStepUpdate) STimeStr() string {
	if s.STime == nil || s.STime.IsZero() {
		return ""
	}
	return s.STime.Format(time.RFC3339)
}

func (s *SStepUpdate) ETimeStr() string {
	if s.ETime == nil || s.ETime.IsZero() {
		return ""
	}
	return s.ETime.Format(time.RFC3339)
}

type SSteps []*SStep

func (s SSteps) Len() int {
	return len(s)
}

func (s SSteps) Less(i, j int) bool {
	return s[i].Name < s[j].Name
}

func (s SSteps) Swap(i, j int) {
	s[i], s[j] = s[j], s[i]
}
