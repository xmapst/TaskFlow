package iproto

type SFileRes struct {
	Name    string `json:"name" yaml:"name"`
	Path    string `json:"path" yaml:"path"`
	Size    int64  `json:"size" yaml:"size"`
	Mode    string `json:"mode" yaml:"mode"`
	ModTime int64  `json:"modTime" yaml:"modTime"`
	IsDir   bool   `json:"isDir" yaml:"isDir"`
}

type SFileListRes struct {
	Total int       `json:"total" yaml:"total"`
	Files SFilesRes `json:"files" yaml:"files"`
}

type SFilesRes []*SFileRes

type WorkspaceDirectory struct {
	Kind string `json:"kind"`
	SFileListRes
}

type WorkspaceFile struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	ContentType string `json:"contentType"`
	Size        int64  `json:"size"`
	Offset      int64  `json:"offset"`
	EOF         bool   `json:"eof"`
	Data        []byte `json:"data"`
}

type WorkspaceTarget struct {
	Task   string `json:"task"`
	Path   string `json:"path"`
	Offset int64  `json:"offset"`
}
