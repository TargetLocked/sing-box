package option

import (
	"github.com/sagernet/sing/common/byteformats"
	"github.com/sagernet/sing/common/json/badoption"
)

type SelectorOutboundOptions struct {
	Outbounds                 []string `json:"outbounds" reference:"outbound"`
	Default                   string   `json:"default,omitempty" reference:"outbound"`
	InterruptExistConnections bool     `json:"interrupt_exist_connections,omitempty"`
}

type URLTestOutboundOptions struct {
	Outbounds                 []string           `json:"outbounds" reference:"outbound"`
	URL                       string             `json:"url,omitempty"`
	Interval                  badoption.Duration `json:"interval,omitempty"`
	Tolerance                 uint16             `json:"tolerance,omitempty"`
	IdleTimeout               badoption.Duration `json:"idle_timeout,omitempty"`
	InterruptExistConnections bool               `json:"interrupt_exist_connections,omitempty"`
	MaxSuccessiveFailures     uint16             `json:"max_successive_failures,omitempty"`
	JitterFactor              float64            `json:"jitter_factor,omitempty"`

	Bandwidth *URLTestBandwidthOptions `json:"bandwidth,omitempty"`
}

type URLTestBandwidthOptions struct {
	Target        *byteformats.NetworkBytesCompat `json:"target,omitempty"`
	URL           string                          `json:"url,omitempty"`
	ReferenceSize *byteformats.MemoryBytes        `json:"reference_size,omitempty"`
	Expire        badoption.Duration              `json:"expire,omitempty"`
	SuspectAfter  badoption.Duration              `json:"suspect_after,omitempty"`
	ProbeTimeout  badoption.Duration              `json:"probe_timeout,omitempty"`
	ProbeMaxSize  *byteformats.MemoryBytes        `json:"probe_max_size,omitempty"`
	SkipExpensive bool                            `json:"skip_expensive,omitempty"`
	PauseAfter    uint16                          `json:"pause_after,omitempty"`
	PauseDuration badoption.Duration              `json:"pause_duration,omitempty"`
}
