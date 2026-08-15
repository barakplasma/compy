package transcoder

import (
	"math"
	"mime"
	"strconv"
	"strings"
)

// acceptsMediaType reports whether candidate is accepted by an HTTP Accept header.
func acceptsMediaType(header, candidate string) bool {
	if strings.TrimSpace(header) == "" {
		return true
	}

	candidateType, _, err := mime.ParseMediaType(candidate)
	if err != nil {
		return false
	}
	candidateType = strings.ToLower(candidateType)
	candidateParts := strings.Split(candidateType, "/")
	if len(candidateParts) != 2 || strings.ContainsAny(candidateParts[0], "* ") || strings.ContainsAny(candidateParts[1], "* ") {
		return false
	}

	bestSpecificity := -1
	bestQuality := 0.0
	for _, rawRange := range strings.Split(header, ",") {
		mediaRange, params, err := mime.ParseMediaType(strings.TrimSpace(rawRange))
		if err != nil {
			continue
		}
		quality, ok := acceptQuality(params)
		if !ok {
			continue
		}
		mediaRange = strings.ToLower(mediaRange)
		rangeParts := strings.Split(mediaRange, "/")
		if !validMediaRange(rangeParts) || !matchesMediaRange(rangeParts, candidateParts) {
			continue
		}

		specificity := 0
		if rangeParts[0] == candidateParts[0] {
			specificity = 1
			if rangeParts[1] == candidateParts[1] {
				specificity = 2
			}
		}
		if specificity > bestSpecificity {
			bestSpecificity = specificity
			bestQuality = quality
		}
	}

	return bestSpecificity >= 0 && bestQuality > 0
}

func acceptQuality(params map[string]string) (float64, bool) {
	quality := 1.0
	if raw, present := params["q"]; present {
		parsed, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed < 0 || parsed > 1 {
			return 0, false
		}
		quality = parsed
	}
	return quality, true
}

func matchesMediaRange(mediaRange, candidate []string) bool {
	return (mediaRange[0] == "*" || mediaRange[0] == candidate[0]) &&
		(mediaRange[1] == "*" || mediaRange[1] == candidate[1])
}

func validMediaRange(mediaRange []string) bool {
	if len(mediaRange) != 2 || mediaRange[0] == "" || mediaRange[1] == "" {
		return false
	}
	if mediaRange[0] == "*" {
		return mediaRange[1] == "*"
	}
	if mediaRange[1] == "*" {
		return !strings.Contains(mediaRange[0], "*")
	}
	if strings.ContainsAny(mediaRange[0], "* ") || strings.ContainsAny(mediaRange[1], "* ") {
		return false
	}
	return true
}
