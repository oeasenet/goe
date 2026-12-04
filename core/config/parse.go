package config

import (
	"strconv"
	"strings"
	"time"
)

// The parse functions turn the text of key's value into a getter's type, for
// the environment and for overrides alike. Empty text reads as zero. Text that
// does not parse is reported through failed and reads as what the standard
// library returned for it: zero, or the nearest limit for a number out of
// range.

func parseInt(key, val string, failed func(key, value, kind string)) int {
	if val == "" {
		return 0
	}

	i, err := strconv.Atoi(val)
	if err != nil {
		failed(key, val, "int")
	}
	return i
}

func parseInt64(key, val string, failed func(key, value, kind string)) int64 {
	if val == "" {
		return 0
	}

	i, err := strconv.ParseInt(val, 10, 64)
	if err != nil {
		failed(key, val, "int64")
	}
	return i
}

func parseFloat64(key, val string, failed func(key, value, kind string)) float64 {
	if val == "" {
		return 0
	}

	f, err := strconv.ParseFloat(val, 64)
	if err != nil {
		failed(key, val, "float64")
	}
	return f
}

func parseBool(key, val string, failed func(key, value, kind string)) bool {
	if val == "" {
		return false
	}

	b, err := strconv.ParseBool(val)
	if err != nil {
		failed(key, val, "bool")
	}
	return b
}

func parseDuration(key, val string, failed func(key, value, kind string)) time.Duration {
	if val == "" {
		return 0
	}

	d, err := time.ParseDuration(val)
	if err != nil {
		failed(key, val, "duration")
	}
	return d
}

// parseStringSlice splits val at commas, trimming each part and dropping the
// empty ones.
func parseStringSlice(val string) []string {
	if val == "" {
		return []string{}
	}

	parts := strings.Split(val, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			result = append(result, trimmed)
		}
	}

	return result
}
