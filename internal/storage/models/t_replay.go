package models

// SReplay records the database identity of a finalized terminal
// recording and the file containing its cast data. Keeping this mapping in the
// database allows replay listings to be paginated without scanning the replay
// directory on every request.
type SReplay struct {
	SBase
	Date     string `json:"date"`      // 录像日期
	ReplayID string `json:"replay_id"` // 录像标识
	FilePath string `json:"file_path"` // 录像文件相对路径
	Size     int64  `json:"size"`      // 压缩文件大小
}
