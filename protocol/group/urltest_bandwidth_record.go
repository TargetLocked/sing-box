package group

import (
	"math"
	"sync"
	"time"

	"github.com/sagernet/sing-box/adapter"
	C "github.com/sagernet/sing-box/constant"
	E "github.com/sagernet/sing/common/exceptions"
	F "github.com/sagernet/sing/common/format"
	"github.com/sagernet/sing/common/json"
	"github.com/sagernet/sing/service"
)

const (
	// bandwidthRecordHalfLife is how long it takes until past wins and losses count half.
	bandwidthRecordHalfLife = 24 * time.Hour
	// minBandwidthRecord is the number of wins and losses below which a record is dropped.
	minBandwidthRecord = 0.01
)

// bandwidthRecords remembers how often outbounds reached the target speed.
//
// Unlike results, records survive network changes and restarts. They only tell which outbounds
// to avoid at first, before there is a result. All methods must be called with bandwidthMonitor.access
// locked.
type bandwidthRecords struct {
	// connection is the type of the default interface. Each has its own records,
	// since the speed of an outbound also depends on the internet provider.
	connection string
	entries    map[string]map[string]bandwidthRecord
	// losses are the speeds of outbounds that failed since any outbound passed. They count once another
	// one passes. Until then, the local network may be the slow one.
	losses map[string]uint64

	cacheFile  adapter.CacheFile
	saveAccess sync.Mutex
}

type bandwidthRecord struct {
	Wins   float64 `json:"wins"`
	Losses float64 `json:"losses"`
	// Speed is the average of failed probes, in bytes per second.
	Speed float64 `json:"speed"`
	// Updated is when Wins and Losses had these values.
	Updated time.Time `json:"updated"`
}

type savedBandwidthRecords struct {
	Target  uint64                                `json:"target"`
	Entries map[string]map[string]bandwidthRecord `json:"entries"`
}

// at returns the record with the wins and losses left at a later time.
func (r bandwidthRecord) at(now time.Time) bandwidthRecord {
	// Use the wall clock, which also runs while the device sleeps.
	now = now.Round(0)
	factor := math.Exp2(-max(now.Sub(r.Updated), 0).Hours() / bandwidthRecordHalfLife.Hours())
	r.Wins *= factor
	r.Losses *= factor
	r.Updated = now
	return r
}

// winRate starts at 1. The extra win does not fade, so the rate returns to 1 as losses do.
func (r bandwidthRecord) winRate() float64 {
	return (r.Wins + 1) / (r.Wins + r.Losses + 1)
}

func (r *bandwidthRecords) load(tag string, now time.Time) bandwidthRecord {
	return r.entries[r.connection][tag].at(now)
}

func (r *bandwidthRecords) store(tag string, record bandwidthRecord) {
	if r.entries == nil {
		r.entries = make(map[string]map[string]bandwidthRecord)
	}
	if r.entries[r.connection] == nil {
		r.entries[r.connection] = make(map[string]bandwidthRecord)
	}
	r.entries[r.connection][tag] = record
}

func (r *bandwidthRecords) addWin(tag string, now time.Time) {
	record := r.load(tag, now)
	record.Wins++
	r.store(tag, record)
}

// addLoss keeps the loss until another outbound passes.
func (r *bandwidthRecords) addLoss(tag string, speed uint64) {
	if r.losses == nil {
		r.losses = make(map[string]uint64)
	}
	r.losses[tag] = speed
}

// confirmLosses counts the kept losses, now that the outbound tag passed. It reports whether there were any.
func (r *bandwidthRecords) confirmLosses(tag string, now time.Time) bool {
	delete(r.losses, tag)
	if len(r.losses) == 0 {
		return false
	}
	for lostTag, speed := range r.losses {
		record := r.load(lostTag, now)
		record.Speed = (record.Speed*record.Losses + float64(speed)) / (record.Losses + 1)
		record.Losses++
		r.store(lostTag, record)
	}
	clear(r.losses)
	return true
}

// networkChanged drops the kept losses and switches to the records of the current connection type.
func (r *bandwidthRecords) networkChanged(connection string) {
	r.connection = connection
	clear(r.losses)
}

func (r *bandwidthRecords) format(tag string, now time.Time) string {
	record := r.load(tag, now)
	return F.ToString("win rate on ", r.connection, " ", int(math.Round(record.winRate()*100)), "%")
}

// connectionType returns the type of the default interface.
func (m *bandwidthMonitor) connectionType() string {
	networkManager := service.FromContext[adapter.NetworkManager](m.group.ctx)
	// The type is only known if the platform reports the interfaces.
	if networkManager != nil && len(networkManager.NetworkInterfaces()) > 0 {
		networkInterface := networkManager.DefaultNetworkInterface()
		if networkInterface != nil {
			return networkInterface.Type.String()
		}
	}
	return C.InterfaceTypeOther.String()
}

// start loads the saved records.
func (m *bandwidthMonitor) start() {
	if m == nil {
		return
	}
	connection := m.connectionType()
	var (
		saved savedBandwidthRecords
		err   error
	)
	cacheFile := service.FromContext[adapter.CacheFile](m.group.ctx)
	if cacheFile != nil && m.groupTag != "" {
		content := cacheFile.LoadURLTestBandwidth(m.groupTag)
		if len(content) > 0 {
			err = json.Unmarshal(content, &saved)
		}
	} else {
		cacheFile = nil
	}
	m.access.Lock()
	m.records.cacheFile = cacheFile
	m.records.connection = connection
	// Wins and losses say nothing about another target.
	if err == nil && saved.Target == m.target {
		m.records.entries = saved.Entries
	}
	m.access.Unlock()
	if err != nil {
		m.logger.Error(E.Cause(err, "load bandwidth records"))
	}
}

// saveRecords writes the records to the cache file in the background. It must be called with access locked.
func (m *bandwidthMonitor) saveRecords() {
	cacheFile := m.records.cacheFile
	if cacheFile == nil {
		return
	}
	go func() {
		// Saves that overlap must not leave the older records in the file.
		m.records.saveAccess.Lock()
		defer m.records.saveAccess.Unlock()
		m.access.Lock()
		now := time.Now()
		saved := savedBandwidthRecords{Target: m.target, Entries: make(map[string]map[string]bandwidthRecord)}
		for connection, entries := range m.records.entries {
			savedEntries := make(map[string]bandwidthRecord)
			for tag, record := range entries {
				record = record.at(now)
				if record.Wins+record.Losses >= minBandwidthRecord {
					savedEntries[tag] = record
				}
			}
			saved.Entries[connection] = savedEntries
		}
		m.access.Unlock()
		content, err := json.Marshal(saved)
		if err == nil {
			err = cacheFile.StoreURLTestBandwidth(m.groupTag, content)
		}
		if err != nil && !m.group.closed.Load() {
			m.logger.Error(E.Cause(err, "save bandwidth records"))
		}
	}()
}
