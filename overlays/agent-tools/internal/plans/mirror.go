package plans

import "time"

// ItemTiming is an item's local scheduled time.
type ItemTiming struct {
	Scheduled        time.Time
	ScheduledHasTime bool
}

// ItemTiming reads timing metadata for the plan and all its parts.
func (p Plan) ItemTiming() (map[string]ItemTiming, error) {
	items, err := p.itemList()
	if err != nil {
		return nil, err
	}
	out := make(map[string]ItemTiming, len(items))
	for _, it := range items {
		out[it.ID] = ItemTiming{Scheduled: it.Scheduled, ScheduledHasTime: it.ScheduledHasTime}
	}
	return out, nil
}
