package urltest

import (
	"time"

	"github.com/sagernet/sing-box/adapter"
)

// MaxSamples is the number of recent test results kept for each outbound.
const MaxSamples = 10

// Sample is one result of a group test. Unlike the history, it is kept when a later test fails.
type Sample struct {
	Time   time.Time
	Delay  uint16
	Failed bool
}

// LoadURLTestSamples returns the samples of an outbound taken after since, oldest first.
func (s *HistoryStorage) LoadURLTestSamples(tag string, since time.Time) []Sample {
	s.access.RLock()
	defer s.access.RUnlock()
	var samples []Sample
	for _, sample := range s.samples[tag] {
		if sample.Time.After(since) {
			samples = append(samples, sample)
		}
	}
	return samples
}

// recordSamples must be called with access locked.
func (s *HistoryStorage) recordSamples(testedAt time.Time, stored map[string]*adapter.URLTestHistory, failed []string) {
	if len(stored) == 0 {
		// If nothing passed, the local network is probably down, which says nothing about the outbounds.
		return
	}
	for tag, history := range stored {
		s.recordSample(tag, Sample{Time: testedAt, Delay: history.Delay})
	}
	for _, tag := range failed {
		s.recordSample(tag, Sample{Time: testedAt, Failed: true})
	}
}

func (s *HistoryStorage) recordSample(tag string, sample Sample) {
	if s.samples == nil {
		s.samples = make(map[string][]Sample)
	}
	samples := append(s.samples[tag], sample)
	if len(samples) > MaxSamples {
		samples = samples[len(samples)-MaxSamples:]
	}
	s.samples[tag] = samples
}
