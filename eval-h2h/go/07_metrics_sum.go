package metrics

import "encoding/json"

func SumValues(raw []byte) (int64, error) {
	var rows []map[string]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		return 0, err
	}
	var total int64
	for _, row := range rows {
		total += row["value"].(int64)
	}
	return total, nil
}
