package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"
)

type KnownDevice struct {
	IPAddrs  []string `json:"ipaddrs"`
	IP6Addrs []string `json:"ip6addrs"`
	Name     string   `json:"name,omitempty"` // some devices don’t have a name
}

type Client struct {
	Mac           string `json:"mac"`
	Signal        int    `json:"signal"`
	SignalAvg     int    `json:"signal_avg"`
	Noise         int    `json:"noise"`
	Inactive      int    `json:"inactive"`
	ConnectedTime int    `json:"connected_time"`
	Thr           int    `json:"thr"`
	Authorized    bool   `json:"authorized"`
	Authenticated bool   `json:"authenticated"`
	Preamble      string `json:"preamble"`
	Wme           bool   `json:"wme"`
	Mfp           bool   `json:"mfp"`
	Tdls          bool   `json:"tdls"`
	MeshLlid      int    `json:"mesh llid"`
	MeshPlid      int    `json:"mesh plid"`
	MeshPlink     string `json:"mesh plink"`
	MeshLocalPS   string `json:"mesh local PS"`
	MeshPeerPS    string `json:"mesh peer PS"`
	MeshNonPeerPS string `json:"mesh non-peer PS"`
	Rx            struct {
		DropMisc int  `json:"drop_misc"`
		Packets  int  `json:"packets"`
		Bytes    int  `json:"bytes"`
		Ht       bool `json:"ht"`
		Vht      bool `json:"vht"`
		He       bool `json:"he"`
		Eht      bool `json:"eht"`
		Mhz      int  `json:"mhz"`
		Rate     int  `json:"rate"`
	} `json:"rx"`
	Tx struct {
		Failed  int  `json:"failed"`
		Retries int  `json:"retries"`
		Packets int  `json:"packets"`
		Bytes   int  `json:"bytes"`
		Ht      bool `json:"ht"`
		Vht     bool `json:"vht"`
		He      bool `json:"he"`
		Eht     bool `json:"eht"`
		Mhz     int  `json:"mhz"`
		Rate    int  `json:"rate"`
	} `json:"tx"`
	StationID  string      `json:"station_id,omitempty"`
	StationURL string      `json:"station_url,omitempty"`
	Iface      string      `json:"iface,omitempty"`
	Name       string      `json:"name,omitempty"`
	LastSeen   time.Time   `json:"last_seen"`
	DeviceInfo KnownDevice `json:"device_info,omitempty"`
}

var (
	store = NewStore()
)

// failureLog logs a problem when it starts and when it ends, not on every poll.
type failureLog map[string]bool

func (failing failureLog) report(what string, err error) {
	switch {
	case err != nil && !failing[what]:
		log.Printf("%s failed: %v", what, err)
	case err == nil && failing[what]:
		log.Printf("%s recovered", what)
	}
	failing[what] = err != nil
}

func startPollers(cfg *Config, presence *PresenceTracker) {
	resolver := NewResolver(1 * time.Hour)

	for _, s := range cfg.Stations {
		st := s
		// populate stationMap
		stationMap[st.ID] = &st
		go func() {
			interval := time.Duration(cfg.PollInterval) * time.Second
			failures := make(failureLog)
			for {
				failures.report("poll "+st.ID, pollStation(st, resolver, presence, failures))
				notifyClientsUpdate()
				time.Sleep(interval)
			}
		}()
	}
}

func DeviceToString(mac string, d KnownDevice) string {
	ip := strings.Join(d.IPAddrs, ",")
	if len(d.IP6Addrs) > 0 {
		if ip != "" {
			ip += " "
		}
		ip += "(" + strings.Join(d.IP6Addrs, ", ") + ")"
	}
	return fmt.Sprintf("%s [%s] %s", ip, mac, d.Name)
}

func pollStation(st StationConfig, resolver *Resolver, presence *PresenceTracker, failures failureLog) error {
	client := &UbusClient{
		Host:     st.Host,
		Username: st.Username,
		Password: st.Password,
	}
	token, err := client.ubusLoginCached()
	if err != nil {
		return err
	}
	// Associations first: the lookups below can be slow and are only for display.
	associated := make(map[string][]Client, len(st.Ifaces))
	seenAt := time.Now()
	retriedLogin := false
	for _, iface := range st.Ifaces {
		clients, err := fetchAssocList(st, token, iface)
		if err != nil && !retriedLogin {
			// retry with a new login, once per poll
			retriedLogin = true
			newToken, _, loginErr := client.ubusLogin()
			if loginErr != nil {
				err = loginErr
			} else {
				token = newToken
				clients, err = fetchAssocList(st, token, iface)
			}
		}
		failures.report("poll "+st.ID+" "+iface, err)
		if err != nil {
			continue
		}
		associated[iface] = clients

		macs := make([]string, 0, len(clients))
		for _, c := range clients {
			macs = append(macs, c.Mac)
		}
		presence.Observe(st.ID, iface, macs)
	}

	// HostHints for MAC→IP Mapping
	devices := make(map[string]KnownDevice)
	arp, err := resolver.GetARP(st, token)
	if err != nil {
		log.Printf("getARP error: %v", err)
	}
	if devicesMap, err := ubusCallHostDevices(st, token, "luci-rpc", "getHostHints", map[string]interface{}{}); err == nil {
		for mac, v := range devicesMap {
			deviceBytes, _ := json.Marshal(v)
			var d KnownDevice
			if err := json.Unmarshal(deviceBytes, &d); err != nil {
				log.Printf("ignoring malformed host hint from %s: %v", st.ID, err)
				continue
			}
			if d.Name == "" {
				for _, ip := range d.IPAddrs {
					host, err := resolver.LookupAddr(ip)
					if (err == nil) && (host != ip) {
						d.Name = ip
						break
					}
				}
			}
			if len(d.IPAddrs) == 0 && d.Name != "" {
				d.IPAddrs, _ = resolver.LookupHost(d.Name)
			}
			// Fallback to ARP if no IPs in openwrt or no name to resolve
			if len(d.IPAddrs) == 0 {
				if ip, ok := arp[strings.ToLower(mac)]; ok {
					d.IPAddrs = []string{ip}
				}
			}
			devices[mac] = d
		}
	}
	for _, iface := range st.Ifaces {
		for _, c := range associated[iface] {
			c.LastSeen = seenAt
			c.DeviceInfo = devices[c.Mac]
			if c.DeviceInfo.IPAddrs == nil {
				c.DeviceInfo.IPAddrs = []string{}
			}
			if c.DeviceInfo.IP6Addrs == nil {
				c.DeviceInfo.IP6Addrs = []string{}
			}
			c.StationID = st.ID
			c.StationURL = formatStationURL(st.Host)
			c.Iface = iface
			c.Name = st.Name
			store.Upsert(c)
		}
	}
	return nil
}

func fetchAssocList(st StationConfig, token, iface string) ([]Client, error) {
	parsed, err := ubusCallHostDevices(st, token, "iwinfo", "assoclist", map[string]string{"device": iface})
	if err != nil {
		return nil, err
	}
	return parseAssocList(parsed)
}

// parseAssocList rejects a reply that does not list every client, so that it is
// not mistaken for absent clients. Other fields are for display: a value of an
// unexpected type is skipped.
func parseAssocList(reply map[string]interface{}) ([]Client, error) {
	raw, err := json.Marshal(reply)
	if err != nil {
		return nil, fmt.Errorf("encode assoclist: %w", err)
	}
	var wrapper struct {
		Results []Client `json:"results"`
	}
	var typeErr *json.UnmarshalTypeError
	if err := json.Unmarshal(raw, &wrapper); err != nil && !errors.As(err, &typeErr) {
		return nil, fmt.Errorf("invalid assoclist: %w", err)
	}
	if wrapper.Results == nil {
		return nil, fmt.Errorf("invalid assoclist: no results")
	}
	for _, c := range wrapper.Results {
		if _, err := normalizeMAC(c.Mac); err != nil {
			return nil, fmt.Errorf("invalid assoclist: %w", err)
		}
	}
	return wrapper.Results, nil
}

func formatStationURL(host string) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return ""
	}
	if strings.HasPrefix(host, "http://") || strings.HasPrefix(host, "https://") {
		return strings.TrimRight(host, "/") + "/"
	}
	return "http://" + strings.TrimLeft(host, "/") + "/"
}

func notifyClientsUpdate() {
	clients := store.List()
	b, _ := json.Marshal(map[string]interface{}{"clients": clients})
	broadcastWebsocket(b)
}

func StartPoller(ctx context.Context, interval time.Duration, st StationConfig, ub *UbusClient) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	backoffBase := time.Second
	backoffMax := 30 * time.Second
	var backoff time.Duration

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			token, err := ub.ubusLoginCachedContext(ctx)
			if err != nil {
				log.Printf("[poller] login failed: %v", err)
				if backoff == 0 {
					backoff = backoffBase
				} else {
					backoff *= 2
					if backoff > backoffMax {
						backoff = backoffMax
					}
				}
				select {
				case <-time.After(backoff):
					continue
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			backoff = 0

			val, err := ubusCallHostContext(ctx, st, token, "wifi", "status", nil)
			if err != nil {
				log.Printf("[poller] ubus call failed: %v", err)
				continue
			}
			_ = val
		}
	}
}
