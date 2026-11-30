package main

import (
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"net"
	"strings"
	"sync"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"
)

const (
	stateHome    = "home"
	stateNotHome = "not_home"

	presenceTick      = time.Second
	mqttRetryInterval = 10 * time.Second
	mqttTimeout       = 10 * time.Second
)

// presenceSource is one wireless interface on one station. Each is tracked on
// its own, so a failing interface does not invalidate the others.
type presenceSource struct {
	stationID string
	iface     string
}

// observation is the result of the last successful poll of a source.
// Before the first poll, at is the start time.
type observation struct {
	at   time.Time
	macs map[string]struct{}
}

type mqttMessage struct {
	topic   string
	payload []byte
}

// mqttConn is the part of the MQTT client the tracker needs.
type mqttConn interface {
	Connected() bool
	Connect() error
	Publish(mqttMessage) error
	Close()
}

// PresenceTracker collects observations from the pollers. A single goroutine
// (Run) evaluates them and owns the MQTT connection, so a slow or missing
// broker never blocks polling.
type PresenceTracker struct {
	mu       sync.Mutex // guards sources and lastSeen
	sources  map[presenceSource]observation
	lastSeen map[string]time.Time

	devices           map[string]PresenceDevice
	discovery         []mqttMessage
	topicPrefix       string
	notHomeDelay      time.Duration
	stationTimeout    time.Duration
	republishInterval time.Duration

	// Only used by the Run goroutine.
	conn        mqttConn
	states      map[string]string // last decided state, by MAC
	published   map[string]string // last state sent on this connection, by MAC; nil until discovery was sent
	lastPublish time.Time         // last time all states were sent
	nextConnect time.Time
	failures    failureLog
}

type mqttDiscoveryDevice struct {
	Identifiers  []string `json:"identifiers"`
	Name         string   `json:"name"`
	Manufacturer string   `json:"manufacturer"`
	Model        string   `json:"model"`
}

type mqttDiscoveryConfig struct {
	Name           string              `json:"name"`
	UniqueID       string              `json:"unique_id"`
	StateTopic     string              `json:"state_topic"`
	PayloadHome    string              `json:"payload_home"`
	PayloadNotHome string              `json:"payload_not_home"`
	SourceType     string              `json:"source_type"`
	Device         mqttDiscoveryDevice `json:"device"`
}

func newMQTTDiscoveryConfig(device PresenceDevice, stateTopic, idPrefix string) mqttDiscoveryConfig {
	return mqttDiscoveryConfig{
		Name:           device.Name,
		UniqueID:       idPrefix + "_" + strings.ReplaceAll(device.MAC, ":", ""),
		StateTopic:     stateTopic,
		PayloadHome:    stateHome,
		PayloadNotHome: stateNotHome,
		SourceType:     "router",
		Device: mqttDiscoveryDevice{
			Identifiers:  []string{idPrefix},
			Name:         "OpenWrt AP Dashboard",
			Manufacturer: "OpenWrt AP Dashboard",
			Model:        "Wi-Fi presence tracker",
		},
	}
}

func normalizeMAC(value string) (string, error) {
	hw, err := net.ParseMAC(strings.TrimSpace(value))
	if err != nil || len(hw) != 6 {
		return "", fmt.Errorf("invalid MAC address %q", value)
	}
	return strings.ToLower(hw.String()), nil
}

func NewPresenceTracker(config MQTTConfig, presence PresenceConfig, stations []StationConfig, pollInterval time.Duration) (*PresenceTracker, error) {
	if len(presence.Devices) == 0 {
		return nil, nil
	}
	if strings.TrimSpace(config.Broker) == "" {
		return nil, fmt.Errorf("mqtt.broker is required when presence.devices are configured")
	}
	if config.ClientID == "" {
		config.ClientID = "openwrt-ap-dashboard"
	}
	if config.TopicPrefix == "" {
		config.TopicPrefix = "openwrt/presence"
	}
	if config.DiscoveryPrefix == "" {
		config.DiscoveryPrefix = "homeassistant"
	}
	if config.DiscoveryIDPrefix == "" {
		config.DiscoveryIDPrefix = "openwrt_ap_dashboard"
	}
	config.DiscoveryPrefix = strings.Trim(config.DiscoveryPrefix, "/")
	config.DiscoveryIDPrefix = strings.TrimSpace(config.DiscoveryIDPrefix)
	if config.DiscoveryIDPrefix == "" {
		return nil, fmt.Errorf("mqtt.discovery_id_prefix must not be empty")
	}

	started := time.Now()
	tracker := &PresenceTracker{
		sources:           make(map[presenceSource]observation),
		lastSeen:          make(map[string]time.Time),
		devices:           make(map[string]PresenceDevice, len(presence.Devices)),
		topicPrefix:       strings.Trim(config.TopicPrefix, "/"),
		notHomeDelay:      time.Duration(presence.NotHomeDelaySeconds) * time.Second,
		stationTimeout:    max(time.Duration(presence.StationTimeoutSeconds)*time.Second, 3*pollInterval),
		republishInterval: time.Duration(presence.RepublishIntervalSeconds) * time.Second,
		states:            make(map[string]string),
		failures:          make(failureLog),
	}

	stationIDs := make(map[string]struct{}, len(stations))
	for _, station := range stations {
		if _, duplicate := stationIDs[station.ID]; duplicate {
			return nil, fmt.Errorf("station id %q is used more than once", station.ID)
		}
		stationIDs[station.ID] = struct{}{}
		for _, iface := range station.Ifaces {
			tracker.sources[presenceSource{stationID: station.ID, iface: iface}] = observation{at: started}
		}
	}
	if len(tracker.sources) == 0 {
		return nil, fmt.Errorf("at least one station interface is required when presence.devices are configured")
	}

	for _, device := range presence.Devices {
		mac, err := normalizeMAC(device.MAC)
		if err != nil {
			return nil, fmt.Errorf("invalid presence device MAC: %w", err)
		}
		device.MAC = mac
		if device.Name == "" {
			device.Name = mac
		}
		tracker.devices[mac] = device
		tracker.lastSeen[mac] = started
	}
	for _, device := range tracker.devices {
		discovery := newMQTTDiscoveryConfig(device, tracker.stateTopic(device.MAC), config.DiscoveryIDPrefix)
		payload, err := json.Marshal(discovery)
		if err != nil {
			return nil, fmt.Errorf("encode MQTT discovery for %s: %w", device.MAC, err)
		}
		tracker.discovery = append(tracker.discovery, mqttMessage{
			topic:   config.DiscoveryPrefix + "/device_tracker/" + discovery.UniqueID + "/config",
			payload: payload,
		})
	}
	tracker.conn = newPahoConn(config)
	return tracker, nil
}

func (tracker *PresenceTracker) stateTopic(mac string) string {
	return tracker.topicPrefix + "/" + strings.ReplaceAll(mac, ":", "") + "/state"
}

// Observe records the clients associated with one interface. It must only be
// called after a successful poll: not calling it means "unknown", not "absent".
func (tracker *PresenceTracker) Observe(stationID, iface string, macs []string) {
	if tracker != nil {
		tracker.observeAt(time.Now(), stationID, iface, macs)
	}
}

func (tracker *PresenceTracker) observeAt(now time.Time, stationID, iface string, macs []string) {
	seen := make(map[string]struct{})
	for _, value := range macs {
		mac, err := normalizeMAC(value)
		if err != nil {
			continue
		}
		if _, tracked := tracker.devices[mac]; tracked {
			seen[mac] = struct{}{}
		}
	}

	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	source := presenceSource{stationID: stationID, iface: iface}
	if _, known := tracker.sources[source]; !known {
		return
	}
	tracker.sources[source] = observation{at: now, macs: seen}
	for mac := range seen {
		tracker.lastSeen[mac] = now
	}
}

// Run evaluates presence and publishes it forever.
func (tracker *PresenceTracker) Run() {
	if tracker == nil {
		return
	}
	for {
		tracker.step(time.Now())
		time.Sleep(presenceTick)
	}
}

func (tracker *PresenceTracker) step(now time.Time) {
	maps.Copy(tracker.states, tracker.evaluate(now))
	if !tracker.conn.Connected() {
		// The broker may lose its retained messages, so the next connection
		// starts with discovery and all states.
		tracker.published = nil
		if now.Before(tracker.nextConnect) {
			return
		}
		tracker.nextConnect = now.Add(mqttRetryInterval)
		if err := tracker.conn.Connect(); err != nil {
			tracker.failures.report("[presence] MQTT", err)
			return
		}
	}
	err := tracker.publishPending(now)
	tracker.failures.report("[presence] MQTT", err)
	if err != nil {
		// Start over on a clean connection instead of guessing what arrived.
		tracker.conn.Close()
		tracker.nextConnect = now.Add(mqttRetryInterval)
	}
}

// evaluate returns the state of every device that can be decided.
//
// A device is home while any live interface lists it. It is not home once every
// live interface was polled at least notHomeDelay after it was last seen. An
// interface that has not answered for stationTimeout is not live and is ignored.
// Without any live interface nothing is known, so the previous state is kept.
func (tracker *PresenceTracker) evaluate(now time.Time) map[string]string {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()

	result := make(map[string]string, len(tracker.devices))
	for mac := range tracker.devices {
		if state := tracker.decide(mac, now); state != "" {
			result[mac] = state
		}
	}
	return result
}

// decide returns "" while the state is unknown. tracker.mu must be held.
func (tracker *PresenceTracker) decide(mac string, now time.Time) string {
	confirmedFrom := tracker.lastSeen[mac].Add(tracker.notHomeDelay)
	state := ""
	confirmed := true
	for _, obs := range tracker.sources {
		if now.Sub(obs.at) > tracker.stationTimeout {
			continue
		}
		if _, listed := obs.macs[mac]; listed {
			return stateHome
		}
		state = stateNotHome
		confirmed = confirmed && !obs.at.Before(confirmedFrom)
	}
	if !confirmed {
		return ""
	}
	return state
}

func (tracker *PresenceTracker) publishPending(now time.Time) error {
	if tracker.published == nil {
		for _, message := range tracker.discovery {
			if err := tracker.conn.Publish(message); err != nil {
				return err
			}
		}
		tracker.published = make(map[string]string, len(tracker.devices))
	}

	republish := now.Sub(tracker.lastPublish) >= tracker.republishInterval
	for mac, state := range tracker.states {
		if !republish && tracker.published[mac] == state {
			continue
		}
		if err := tracker.conn.Publish(mqttMessage{topic: tracker.stateTopic(mac), payload: []byte(state)}); err != nil {
			return err
		}
		if tracker.published[mac] != state {
			log.Printf("[presence] %s is %s", tracker.devices[mac].Name, state)
		}
		tracker.published[mac] = state
	}
	if republish {
		tracker.lastPublish = now
	}
	return nil
}

type pahoConn struct{ client mqtt.Client }

// newPahoConn disables paho's own reconnect: it would resend unacknowledged
// messages, so an outdated state could arrive after a newer one.
func newPahoConn(config MQTTConfig) *pahoConn {
	return &pahoConn{mqtt.NewClient(mqtt.NewClientOptions().
		AddBroker(config.Broker).
		SetClientID(config.ClientID).
		SetUsername(config.Username).
		SetPassword(config.Password).
		SetConnectTimeout(mqttTimeout).
		SetWriteTimeout(mqttTimeout).
		SetCleanSession(true).
		SetAutoReconnect(false))}
}

func (conn *pahoConn) Connected() bool { return conn.client.IsConnectionOpen() }

func (conn *pahoConn) Connect() error {
	if err := waitMQTT(conn.client.Connect()); err != nil {
		conn.Close() // abort an attempt that is still running
		return fmt.Errorf("connect: %w", err)
	}
	return nil
}

func (conn *pahoConn) Publish(message mqttMessage) error {
	if err := waitMQTT(conn.client.Publish(message.topic, 1, true, message.payload)); err != nil {
		return fmt.Errorf("publish to %s: %w", message.topic, err)
	}
	return nil
}

func (conn *pahoConn) Close() { conn.client.Disconnect(250) }

func waitMQTT(token mqtt.Token) error {
	if !token.WaitTimeout(mqttTimeout) {
		return fmt.Errorf("timed out after %s", mqttTimeout)
	}
	return token.Error()
}
