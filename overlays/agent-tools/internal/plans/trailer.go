package plans

import (
	"slices"
	"strings"
)

// StepTrailer is the key of the trailer by which a commit names the steps
// it completes. git matches a trailer's key in any case.
const StepTrailer = "Plan-Step"

// TrailerSteps is the step IDs that value, a StepTrailer's, names: a
// plan's own as S2 and a part's as P1.S2, separated by spaces or commas,
// in order and each once. ok is false where value holds anything else, or
// no ID.
func TrailerSteps(value string) (ids []string, ok bool) {
	for _, id := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		if !stepPattern.MatchString(id) {
			return nil, false
		}
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids, len(ids) > 0
}
