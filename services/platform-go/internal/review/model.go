package review

import (
	"fmt"
	"strings"
)

type LineRange struct {
	Start          int  `json:"start"`
	End            int  `json:"end"`
	IsPureDeletion bool `json:"is_pure_deletion,omitempty"`
}

type ReviewFile struct {
	FileName     string      `json:"file_name"`
	FileContent  string      `json:"file_content,omitempty"`
	ChangedLines []LineRange `json:"changed_lines"`
	Diff         string      `json:"diff"`
}

type Finding struct {
	Severity   int    `json:"severity"`
	File       string `json:"file"`
	Line       int    `json:"line"`
	Message    string `json:"message"`
	Suggestion string `json:"suggestion"`
	Validated  bool   `json:"validated"`
}

func (f Finding) Validate() error {
	if f.Severity < 1 || f.Severity > 10 {
		return fmt.Errorf("severity must be between 1 and 10")
	}
	if strings.TrimSpace(f.File) == "" {
		return fmt.Errorf("file is required")
	}
	if f.Line < 1 {
		return fmt.Errorf("line must be positive")
	}
	if strings.TrimSpace(f.Message) == "" {
		return fmt.Errorf("message is required")
	}
	if strings.TrimSpace(f.Suggestion) == "" {
		return fmt.Errorf("suggestion is required")
	}
	return nil
}
