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
	diffHeader = regexp.MustCompile(`^diff --git (.+)$`)
	hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
	safeRef    = regexp.MustCompile(`^[\w./~^-]+$`)
)

func BuildDiffArgs(cfg Config) ([]string, error) {
	args := []string{"-C", cfg.Workspace, "diff", "--no-color", "--no-textconv", "--submodule=short", "--src-prefix=a/", "--dst-prefix=b/", "--diff-filter=AMRT", "-U0"}
	return appendRevisionRange(args, cfg)
}

func appendRevisionRange(args []string, cfg Config) ([]string, error) {
	if cfg.BaseSHA != "" && cfg.HeadSHA != "" {
		base, err := safeRevision(cfg.BaseSHA, "base_sha")
		if err != nil {
			return nil, err
		}
		head, err := safeRevision(cfg.HeadSHA, "head_sha")
		if err != nil {
			return nil, err
		}
		return append(args, base+"..."+head), nil
	}
	return append(args, "--cached"), nil
}

func safeRevision(value, label string) (string, error) {
	if value == "" || strings.HasPrefix(value, "-") || !safeRef.MatchString(value) {
		return "", fmt.Errorf("invalid %s: %q", label, value)
	}
	return value, nil
}

func ParseDiff(rawDiff, workspace string) []ReviewFile {
	return parseDiffWithPaths(rawDiff, workspace, nil)
}

func parseDiffWithPaths(rawDiff, workspace string, paths []string) []ReviewFile {
	var files []ReviewFile
	currentIndex := -1
	pathIndex := 0
	var diffBuilder strings.Builder
	flush := func() {
		if currentIndex >= 0 {
			files[currentIndex].Diff = diffBuilder.String()
		}
	}
	for _, line := range strings.Split(rawDiff, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			flush()
			fileName := ""
			if pathIndex < len(paths) {
				fileName = paths[pathIndex]
				pathIndex++
			} else if match := diffHeader.FindStringSubmatch(line); match != nil {
				fileName = headerDestination(match[1])
			}
			if fileName == "" {
				currentIndex = -1
				continue
			}
			files = append(files, ReviewFile{FileName: filepath.Join(workspace, filepath.FromSlash(fileName))})
			currentIndex = len(files) - 1
			diffBuilder.Reset()
			diffBuilder.WriteString(line)
			continue
		}
		if currentIndex < 0 {
			continue
		}
		diffBuilder.WriteByte('\n')
		diffBuilder.WriteString(line)
		match := hunkHeader.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		oldCount := parseCount(match[2])
		newStart := mustParse(match[3])
		newCount := parseCount(match[4])
		if newCount > 0 {
			files[currentIndex].ChangedLines = append(files[currentIndex].ChangedLines, LineRange{Start: newStart, End: newStart + newCount - 1})
		} else if oldCount > 0 {
			files[currentIndex].ChangedLines = append(files[currentIndex].ChangedLines, LineRange{Start: newStart, End: newStart, IsPureDeletion: true})
		}
	}
	flush()
	return files
}

func headerDestination(value string) string {
	tokens := gitPathTokens(value)
	if len(tokens) == 2 {
		return strings.TrimPrefix(tokens[1], "b/")
	}
	if strings.Count(value, " b/") == 1 {
		separator := strings.Index(value, " b/")
		return value[separator+3:]
	}
	if !strings.Contains(value, " ") {
		return value
	}
	return ""
}

func gitPathTokens(value string) []string {
	var tokens []string
	for strings.TrimSpace(value) != "" {
		value = strings.TrimLeft(value, " ")
		if value == "" {
			break
		}
		if value[0] == '"' {
			end := 1
			escaped := false
			for end < len(value) {
				if value[end] == '"' && !escaped {
					break
				}
				escaped = value[end] == '\\' && !escaped
				if value[end] != '\\' {
					escaped = false
				}
				end++
			}
			if end >= len(value) {
				return nil
			}
			decoded, err := strconv.Unquote(value[:end+1])
			if err != nil {
				return nil
			}
			tokens = append(tokens, decoded)
			value = value[end+1:]
			continue
		}
		end := strings.IndexByte(value, ' ')
		if end == -1 {
			tokens = append(tokens, value)
			break
		}
		tokens = append(tokens, value[:end])
		value = value[end:]
	}
	return tokens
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
	rootOutput, err := exec.Command("git", "-C", cfg.Workspace, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return nil, "", fmt.Errorf("git repository root: %w", err)
	}
	root := strings.TrimSpace(string(rootOutput))
	rootCfg := cfg
	rootCfg.Workspace = root

	rangeArgs, err := immutableDiffRange(rootCfg)
	if err != nil {
		return nil, "", err
	}
	args := diffArgs(root, rangeArgs)
	output, err := exec.Command("git", args...).Output()
	if err != nil {
		return nil, "", fmt.Errorf("git diff: %w", err)
	}
	if strings.TrimSpace(string(output)) == "" {
		return []ReviewFile{}, "", nil
	}

	nameArgs := []string{"-C", root, "diff", "--no-textconv", "--name-only", "-z", "--diff-filter=AMRT"}
	nameArgs = append(nameArgs, rangeArgs...)
	nameOutput, err := exec.Command("git", nameArgs...).Output()
	if err != nil {
		return nil, "", fmt.Errorf("git diff names: %w", err)
	}
	paths := splitNUL(string(nameOutput))
	headerCount := countDiffHeaders(string(output))
	if len(paths) != headerCount {
		return nil, "", fmt.Errorf("git diff metadata does not match patch: %d paths for %d headers", len(paths), headerCount)
	}
	return parseDiffWithPaths(string(output), root, paths), string(output), nil
}

func diffArgs(workspace string, rangeArgs []string) []string {
	args := []string{"-C", workspace, "diff", "--no-color", "--no-textconv", "--submodule=short", "--src-prefix=a/", "--dst-prefix=b/", "--diff-filter=AMRT", "-U0"}
	return append(args, rangeArgs...)
}

func immutableDiffRange(cfg Config) ([]string, error) {
	if cfg.BaseSHA != "" && cfg.HeadSHA != "" {
		base, err := safeRevision(cfg.BaseSHA, "base_sha")
		if err != nil {
			return nil, err
		}
		head, err := safeRevision(cfg.HeadSHA, "head_sha")
		if err != nil {
			return nil, err
		}
		mergeBaseOutput, err := exec.Command("git", "-C", cfg.Workspace, "merge-base", base, head).Output()
		if err != nil {
			return nil, fmt.Errorf("git merge-base: %w", err)
		}
		mergeBase := strings.TrimSpace(string(mergeBaseOutput))
		return resolveTreeRange(cfg.Workspace, mergeBase, head)
	}
	return resolveTreeRange(cfg.Workspace, "HEAD", "")
}

func resolveTreeRange(workspace, base, head string) ([]string, error) {
	baseTreeOutput, err := exec.Command("git", "-C", workspace, "rev-parse", "--verify", base+"^{tree}").Output()
	if err != nil {
		return nil, fmt.Errorf("git base tree: %w", err)
	}
	baseTree := strings.TrimSpace(string(baseTreeOutput))
	if head == "" {
		indexTreeOutput, err := exec.Command("git", "-C", workspace, "write-tree").Output()
		if err != nil {
			return nil, fmt.Errorf("git index tree: %w", err)
		}
		return []string{baseTree, strings.TrimSpace(string(indexTreeOutput))}, nil
	}
	headTreeOutput, err := exec.Command("git", "-C", workspace, "rev-parse", "--verify", head+"^{tree}").Output()
	if err != nil {
		return nil, fmt.Errorf("git head tree: %w", err)
	}
	return []string{baseTree, strings.TrimSpace(string(headTreeOutput))}, nil
}

func countDiffHeaders(rawDiff string) int {
	count := 0
	for _, line := range strings.Split(rawDiff, "\n") {
		if strings.HasPrefix(line, "diff --git ") {
			count++
		}
	}
	return count
}

func splitNUL(value string) []string {
	parts := strings.Split(value, "\x00")
	if len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}
