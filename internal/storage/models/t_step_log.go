package models

import "uuid"

type SStepLog struct {
	SBase
	StepID    uuid.UUID `json:"step_id"`
	Timestamp int64     `json:"timestamp,omitempty"`
	Line      *int64    `json:"line,omitempty"`
	Content   string    `json:"content,omitempty"`
}

type SStepLogs []*SStepLog

func (l SStepLogs) Len() int {
	return len(l)
}

func (l SStepLogs) Less(i, j int) bool {
	if l[i].Line == nil || l[j].Line == nil {
		return l[i].Timestamp < l[j].Timestamp
	}
	return *l[i].Line < *l[j].Line
}

func (l SStepLogs) Swap(i, j int) {
	l[i], l[j] = l[j], l[i]
}
