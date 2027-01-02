package iceroot

import "strconv"

// PresetEndpoint locates an API on a preset's base URL. A Path is appended to the base URL
// (the HTTPS edge on port 443); a Port is used with /api on the base URL. Zero Port and
// empty Path mark an endpoint whose location has yet to be published.
type PresetEndpoint struct {
	Port uint16
	Path string
}

// NetworkPreset describes the endpoints and pinned identity of a public network.
type NetworkPreset struct {
	ID      string
	BaseURL string
	Relay   PresetEndpoint
	Indexer PresetEndpoint
	Chain   ChainIdentity
	Live    bool
}

// NetworkPresets returns the devnet, testnet and mainnet definitions by name.
func NetworkPresets() map[string]NetworkPreset {
	return map[string]NetworkPreset{
		"devnet": {
			ID: "devnet", BaseURL: "https://api-devnet.iceroot.com",
			Relay: PresetEndpoint{Path: "/api"}, Indexer: PresetEndpoint{Path: "/indexer/api"},
			Chain: ChainIdentity{ChainID: "27668", Hrp: "tice"}, Live: true,
		},
		"testnet": {
			ID: "testnet", BaseURL: "https://api-testnet.iceroot.com",
			Relay: PresetEndpoint{Path: "/api"}, Indexer: PresetEndpoint{Path: "/indexer/api"},
			Chain: ChainIdentity{ChainID: "17668", Hrp: "tice", GenesisHash: "355df584875be7a1f2d5c581afc3e6cb161e70fc9ea114922336139c16a9f454"}, Live: true,
		},
		"mainnet": {
			ID: "mainnet", BaseURL: "https://api-mainnet.iceroot.com",
			Relay: PresetEndpoint{Path: "/api"}, Indexer: PresetEndpoint{Path: "/indexer/api"},
			Chain: ChainIdentity{ChainID: "7668", Hrp: "ice"},
		},
	}
}

func (e PresetEndpoint) url(base string) string {
	if e.Port != 0 {
		return base + ":" + strconv.FormatUint(uint64(e.Port), 10) + "/api"
	}
	if e.Path != "" {
		return base + e.Path
	}
	return ""
}

// Profile returns the network's profile or InvalidProfile while the network is disabled.
func (p NetworkPreset) Profile() (Profile, error) {
	relay, indexer := p.Relay.url(p.BaseURL), p.Indexer.url(p.BaseURL)
	if !p.Live || relay == "" || indexer == "" {
		return Profile{}, &Error{Code: "InvalidProfile", Message: p.ID + " is not live"}
	}
	profile := NewIDDevnet(IDDevnetOptions{
		Relays: []string{relay}, Indexer: indexer, ChainID: p.Chain.ChainID,
	})
	profile.ID = p.ID
	profile.Chain = p.Chain
	return profile, nil
}
