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
		if !exists || finding.Severity > current.Severity || (!current.Validated && finding.Validated) {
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
		return result[i].Line < result[j].Line
	})
	return result
}

func normalize(value string) string { return strings.Join(strings.Fields(strings.ToLower(value)), " ") }
