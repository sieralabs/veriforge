package review

import (
	"bytes"
	"fmt"
	"os"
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
	if (cfg.BaseSHA == "") != (cfg.HeadSHA == "") {
		return nil, fmt.Errorf("base_sha and head_sha must be provided together")
	}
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

	snapshot, err := immutableDiffSnapshot(rootCfg)
	if err != nil {
		return nil, "", err
	}
	defer snapshot.cleanup()
	args := diffArgs(root, snapshot.rangeArgs)
	output, err := gitOutput(args, snapshot.indexPath)
	if err != nil {
		return nil, "", fmt.Errorf("git diff: %w", err)
	}
	if strings.TrimSpace(string(output)) == "" {
		return []ReviewFile{}, "", nil
	}

	nameArgs := []string{"-C", root, "diff", "--no-textconv", "--name-only", "-z", "--diff-filter=AMRT"}
	nameArgs = append(nameArgs, snapshot.rangeArgs...)
	nameOutput, err := gitOutput(nameArgs, snapshot.indexPath)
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

type diffSnapshot struct {
	rangeArgs []string
	indexPath string
	cleanup   func()
}

func immutableDiffSnapshot(cfg Config) (diffSnapshot, error) {
	if (cfg.BaseSHA == "") != (cfg.HeadSHA == "") {
		return diffSnapshot{}, fmt.Errorf("base_sha and head_sha must be provided together")
	}
	if cfg.BaseSHA != "" && cfg.HeadSHA != "" {
		base, err := safeRevision(cfg.BaseSHA, "base_sha")
		if err != nil {
			return diffSnapshot{}, err
		}
		head, err := safeRevision(cfg.HeadSHA, "head_sha")
		if err != nil {
			return diffSnapshot{}, err
		}
		baseCommit, err := resolveCommit(cfg.Workspace, base, "base_sha")
		if err != nil {
			return diffSnapshot{}, err
		}
		headCommit, err := resolveCommit(cfg.Workspace, head, "head_sha")
		if err != nil {
			return diffSnapshot{}, err
		}
		mergeBaseOutput, err := exec.Command("git", "-C", cfg.Workspace, "merge-base", baseCommit, headCommit).Output()
		if err != nil {
			return diffSnapshot{}, fmt.Errorf("git merge-base: %w", err)
		}
		mergeBase := strings.TrimSpace(string(mergeBaseOutput))
		rangeArgs, err := resolveTreeRange(cfg.Workspace, mergeBase, headCommit)
		if err != nil {
			return diffSnapshot{}, err
		}
		return diffSnapshot{rangeArgs: rangeArgs, cleanup: func() {}}, nil
	}
	indexPath, err := stageZeroIndex(cfg.Workspace)
	if err != nil {
		return diffSnapshot{}, err
	}
	headCommit, unborn, err := resolveHeadCommit(cfg.Workspace)
	if err != nil {
		_ = os.Remove(indexPath)
		return diffSnapshot{}, err
	}
	rangeArgs := []string{"--cached"}
	if unborn {
		rangeArgs = append(rangeArgs, "4b825dc642cb6eb9a060e54bf8d69288fbee4904")
	} else {
		rangeArgs = append(rangeArgs, headCommit)
	}
	return diffSnapshot{rangeArgs: rangeArgs, indexPath: indexPath, cleanup: func() { _ = os.Remove(indexPath) }}, nil
}

func resolveTreeRange(workspace, base, head string) ([]string, error) {
	baseTreeOutput, err := exec.Command("git", "-C", workspace, "rev-parse", "--verify", base+"^{tree}").Output()
	if err != nil {
		return nil, fmt.Errorf("git base tree: %w", err)
	}
	baseTree := strings.TrimSpace(string(baseTreeOutput))
	headTreeOutput, err := exec.Command("git", "-C", workspace, "rev-parse", "--verify", head+"^{tree}").Output()
	if err != nil {
		return nil, fmt.Errorf("git head tree: %w", err)
	}
	return []string{baseTree, strings.TrimSpace(string(headTreeOutput))}, nil
}

func resolveCommit(workspace, revision, label string) (string, error) {
	output, err := exec.Command("git", "-C", workspace, "rev-parse", "--verify", revision+"^{commit}").Output()
	if err != nil {
		return "", fmt.Errorf("git %s commit: %w", label, err)
	}
	return strings.TrimSpace(string(output)), nil
}

func resolveHeadCommit(workspace string) (string, bool, error) {
	output, err := exec.Command("git", "-C", workspace, "rev-parse", "--verify", "HEAD^{commit}").Output()
	if err == nil {
		return strings.TrimSpace(string(output)), false, nil
	}
	if symbolic, symbolicErr := exec.Command("git", "-C", workspace, "symbolic-ref", "-q", "HEAD").Output(); symbolicErr == nil && strings.TrimSpace(string(symbolic)) != "" {
		return "", true, nil
	}
	return "", false, fmt.Errorf("git HEAD commit: %w", err)
}

func stageZeroIndex(workspace string) (string, error) {
	entries, err := exec.Command("git", "-C", workspace, "ls-files", "--stage", "-z").Output()
	if err != nil {
		return "", fmt.Errorf("git index entries: %w", err)
	}
	intentToAdd, err := intentToAddPaths(workspace)
	if err != nil {
		return "", err
	}
	stageZero := make([]byte, 0, len(entries))
	for _, record := range bytes.Split(entries, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		metadata := bytes.SplitN(record, []byte{'\t'}, 2)
		if len(metadata) == 2 && len(bytes.Fields(metadata[0])) == 3 && bytes.Equal(bytes.Fields(metadata[0])[2], []byte("0")) && !intentToAdd[string(metadata[1])] {
			stageZero = append(stageZero, record...)
			stageZero = append(stageZero, 0)
		}
	}
	temporary, err := os.CreateTemp("", "veriforge-index-")
	if err != nil {
		return "", fmt.Errorf("create temporary index: %w", err)
	}
	indexPath := temporary.Name()
	if err := temporary.Close(); err != nil {
		os.Remove(indexPath)
		return "", fmt.Errorf("close temporary index: %w", err)
	}
	os.Remove(indexPath)
	command := exec.Command("git", "-C", workspace, "update-index", "--add", "-z", "--index-info")
	command.Env = append(os.Environ(), "GIT_INDEX_FILE="+indexPath)
	command.Stdin = bytes.NewReader(stageZero)
	if output, err := command.CombinedOutput(); err != nil {
		return "", fmt.Errorf("git stage-0 index: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return indexPath, nil
}

func intentToAddPaths(workspace string) (map[string]bool, error) {
	output, err := exec.Command("git", "-C", workspace, "ls-files", "--stage", "--debug").Output()
	if err != nil {
		return nil, fmt.Errorf("git index debug entries: %w", err)
	}
	const intentToAddFlag = uint64(0x20000000)
	paths := make(map[string]bool)
	lines := strings.Split(string(output), "\n")
	for i := 0; i < len(lines); i++ {
		entry := strings.SplitN(lines[i], "\t", 2)
		fields := strings.Fields(entry[0])
		if len(entry) != 2 || len(fields) != 3 {
			continue
		}
		for i++; i < len(lines); i++ {
			flagsMarker := "flags:"
			flagsIndex := strings.Index(lines[i], flagsMarker)
			if flagsIndex < 0 {
				continue
			}
			flags, parseErr := strconv.ParseUint(strings.TrimSpace(lines[i][flagsIndex+len(flagsMarker):]), 16, 64)
			if parseErr == nil && flags&intentToAddFlag != 0 {
				paths[entry[1]] = true
			}
			break
		}
	}
	return paths, nil
}

func gitOutput(args []string, indexPath string) ([]byte, error) {
	command := exec.Command("git", args...)
	if indexPath != "" {
		command.Env = append(os.Environ(), "GIT_INDEX_FILE="+indexPath)
	}
	return command.Output()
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
