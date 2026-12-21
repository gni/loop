package stream

// RemapToolCalls keeps already rendered previews and replay events attached to
// their authoritative call when provider deltas arrived out of index order.
func (sr *StreamRenderer) RemapToolCalls(mapping map[int]int) {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	remap := func(index int) int {
		if target, ok := mapping[index]; ok {
			return target
		}
		return -1
	}
	sr.liveCallViews = remapToolMap(sr.liveCallViews, mapping)
	sr.writeResultLines = remapToolMap(sr.writeResultLines, mapping)
	sr.toolIDs = remapToolMap(sr.toolIDs, mapping)
	for id, event := range sr.toolStates {
		event.Index = remap(event.Index)
		sr.toolStates[id] = event
	}
	sr.liveActiveCall = remap(sr.liveActiveCall)
	sr.liveVisibleCall = remap(sr.liveVisibleCall)
	events := sr.liveReplayEvents[:0]
	for _, event := range sr.liveReplayEvents {
		if event.kind == "tool" {
			event.index = remap(event.index)
			if event.index < 0 {
				continue
			}
		}
		events = append(events, event)
	}
	clear(sr.liveReplayEvents[len(events):])
	sr.liveReplayEvents = events
}

func remapToolMap[T any](source map[int]T, mapping map[int]int) map[int]T {
	result := make(map[int]T, len(source))
	for old, value := range source {
		if target, ok := mapping[old]; ok {
			result[target] = value
		}
	}
	return result
}
