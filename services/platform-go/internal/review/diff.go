package review

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var (
	diffHeader = regexp.MustCompile(`^diff --git a/(.+) b/(.+)$`)
	hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
	safeRef    = regexp.MustCompile(`^[\w./~^-]+$`)
)

func BuildDiffArgs(cfg Config) ([]string, error) {
	args := []string{"-C", cfg.Workspace, "diff", "--diff-filter=AMRT", "-U0"}
	if cfg.BaseSHA != "" && cfg.HeadSHA != "" {
		base, err := safeRevision(cfg.BaseSHA, "base_sha")
		if err != nil {
			return nil, err
		}
		head, err := safeRevision(cfg.HeadSHA, "head_sha")
		if err != nil {
			return nil, err
		}
		args = append(args, base+"..."+head)
	} else {
		args = append(args, "--cached")
	}
	return args, nil
}

func safeRevision(value, label string) (string, error) {
	if value == "" || strings.HasPrefix(value, "-") || !safeRef.MatchString(value) {
		return "", fmt.Errorf("invalid %s: %q", label, value)
	}
	return value, nil
}

func ParseDiff(rawDiff, workspace string) []ReviewFile {
	var files []ReviewFile
	var current *ReviewFile
	for _, line := range strings.Split(rawDiff, "\n") {
		if match := diffHeader.FindStringSubmatch(line); match != nil {
			file := ReviewFile{FileName: filepath.Join(workspace, match[2]), Diff: line}
			files = append(files, file)
			current = &files[len(files)-1]
			continue
		}
		if current == nil {
			continue
		}
		current.Diff += "\n" + line
		match := hunkHeader.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		oldCount := parseCount(match[2])
		newStart := mustParse(match[3])
		newCount := parseCount(match[4])
		if newCount > 0 {
			current.ChangedLines = append(current.ChangedLines, LineRange{Start: newStart, End: newStart + newCount - 1})
		} else if oldCount > 0 {
			current.ChangedLines = append(current.ChangedLines, LineRange{Start: newStart, End: newStart, IsPureDeletion: true})
		}
	}
	return files
}

func parseCount(value string) int {
	if value == "" {
		return 1
	}
	return mustParse(value)
}

func mustParse(value string) int {
	parsed, _ := strconv.Atoi(value)
	return parsed
}

func GetChangedFiles(cfg Config) ([]ReviewFile, string, error) {
	args, err := BuildDiffArgs(cfg)
	if err != nil {
		return nil, "", err
	}
	output, err := exec.Command("git", args...).Output()
	if err != nil {
		return nil, "", fmt.Errorf("git diff: %w", err)
	}
	if strings.TrimSpace(string(output)) == "" {
		return []ReviewFile{}, "", nil
	}
	return ParseDiff(string(output), cfg.Workspace), string(output), nil
}
