package review

import (
	"sort"
	"strconv"
	"strings"
)

func DedupeFindings(input []Finding) []Finding {
	best := make(map[string]Finding, len(input))
	for _, finding := range input {
		if finding.Validate() != nil {
			continue
		}
		key := strings.Join([]string{finding.File, strconv.Itoa(finding.Line), normalize(finding.Message)}, "\x00")
		current, exists := best[key]
		if !exists || betterFinding(finding, current) {
			best[key] = finding
		}
	}
	result := make([]Finding, 0, len(best))
	for _, finding := range best {
		result = append(result, finding)
	}
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].Severity != result[j].Severity {
			return result[i].Severity > result[j].Severity
		}
		if result[i].File != result[j].File {
			return result[i].File < result[j].File
		}
		if result[i].Line != result[j].Line {
			return result[i].Line < result[j].Line
		}
		return normalize(result[i].Message) < normalize(result[j].Message)
	})
	return result
}

func betterFinding(candidate, current Finding) bool {
	if candidate.Severity != current.Severity {
		return candidate.Severity > current.Severity
	}
	if candidate.Validated != current.Validated {
		return candidate.Validated
	}
	if candidate.Suggestion != current.Suggestion {
		return candidate.Suggestion < current.Suggestion
	}
	return candidate.Message < current.Message
}

func normalize(value string) string { return strings.Join(strings.Fields(strings.ToLower(value)), " ") }
