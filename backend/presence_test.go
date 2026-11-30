package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testMAC = "aa:bb:cc:dd:ee:ff"

type fakeConn struct {
	up          bool
	connectErr  error
	publishErr  error
	connects    int
	sent        []string // "topic=payload"
	closedCount int
}

func (conn *fakeConn) Connected() bool { return conn.up }

func (conn *fakeConn) Connect() error {
	conn.connects++
	conn.up = conn.connectErr == nil
	return conn.connectErr
}

func (conn *fakeConn) Publish(message mqttMessage) error {
	if conn.publishErr != nil {
		return conn.publishErr
	}
	conn.sent = append(conn.sent, message.topic+"="+string(message.payload))
	return nil
}

func (conn *fakeConn) Close() { conn.up = false; conn.closedCount++ }

func (conn *fakeConn) take() string {
	sent := strings.Join(conn.sent, " ")
	conn.sent = nil
	return sent
}

const (
	testDiscovery = "homeassistant/config={}"
	testHome      = "test/presence/aabbccddeeff/state=home"
	testNotHome   = "test/presence/aabbccddeeff/state=not_home"
)

// newTestTracker tracks one phone on interfaces "wlan0" of the given stations:
// 30s not-home delay, 300s station timeout, 60s republish interval.
func newTestTracker(stationIDs ...string) (*PresenceTracker, *fakeConn, time.Time) {
	start := time.Now()
	conn := &fakeConn{}
	tracker := &PresenceTracker{
		sources:           make(map[presenceSource]observation),
		lastSeen:          map[string]time.Time{testMAC: start},
		devices:           map[string]PresenceDevice{testMAC: {Name: "Phone", MAC: testMAC}},
		discovery:         []mqttMessage{{"homeassistant/config", []byte("{}")}},
		topicPrefix:       "test/presence",
		notHomeDelay:      30 * time.Second,
		stationTimeout:    300 * time.Second,
		republishInterval: 60 * time.Second,
		conn:              conn,
		states:            make(map[string]string),
		failures:          make(failureLog),
	}
	for _, id := range stationIDs {
		tracker.sources[presenceSource{id, "wlan0"}] = observation{at: start}
	}
	return tracker, conn, start
}

func expectState(t *testing.T, tracker *PresenceTracker, now time.Time, want string) {
	t.Helper()
	if got := tracker.evaluate(now)[testMAC]; got != want {
		t.Fatalf("state = %q, want %q", got, want)
	}
}

func expectSent(t *testing.T, conn *fakeConn, want ...string) {
	t.Helper()
	if got := conn.take(); got != strings.Join(want, " ") {
		t.Fatalf("sent %q, want %q", got, want)
	}
}

func TestHomeDoesNotWaitForOtherStations(t *testing.T) {
	tracker, _, start := newTestTracker("ap", "dead")
	tracker.observeAt(start.Add(time.Second), "ap", "wlan0", []string{"AA:BB:CC:DD:EE:FF"})
	expectState(t, tracker, start.Add(time.Second), stateHome)
}

func TestNotHomeNeedsConfirmationAfterDelay(t *testing.T) {
	tracker, _, start := newTestTracker("ap")
	at := func(seconds int) time.Time { return start.Add(time.Duration(seconds) * time.Second) }
	tracker.observeAt(at(10), "ap", "wlan0", []string{testMAC})
	tracker.observeAt(at(15), "ap", "wlan0", nil)
	expectState(t, tracker, at(15), "")
	expectState(t, tracker, at(60), "") // delay is over, but no poll confirmed it
	tracker.observeAt(at(39), "ap", "wlan0", nil)
	expectState(t, tracker, at(39), "")
	tracker.observeAt(at(40), "ap", "wlan0", nil)
	expectState(t, tracker, at(40), stateNotHome)
	tracker.observeAt(at(41), "ap", "wlan0", []string{testMAC})
	expectState(t, tracker, at(41), stateHome)
}

func TestSilentStationDelaysNotHomeOnlyUntilTimeout(t *testing.T) {
	tracker, _, start := newTestTracker("ap", "dead")
	tracker.observeAt(start.Add(100*time.Second), "ap", "wlan0", nil)
	expectState(t, tracker, start.Add(100*time.Second), "")
	tracker.observeAt(start.Add(301*time.Second), "ap", "wlan0", nil)
	expectState(t, tracker, start.Add(301*time.Second), stateNotHome)
}

func TestSightingOnDeadStationExpires(t *testing.T) {
	tracker, _, start := newTestTracker("ap", "dead")
	tracker.observeAt(start, "dead", "wlan0", []string{testMAC})
	tracker.observeAt(start.Add(300*time.Second), "ap", "wlan0", nil)
	expectState(t, tracker, start.Add(300*time.Second), stateHome)
	tracker.observeAt(start.Add(301*time.Second), "ap", "wlan0", nil)
	expectState(t, tracker, start.Add(301*time.Second), stateNotHome)
}

func TestAllStationsSilentKeepsState(t *testing.T) {
	tracker, conn, start := newTestTracker("ap")
	tracker.observeAt(start, "ap", "wlan0", []string{testMAC})
	tracker.step(start)
	expectSent(t, conn, testDiscovery, testHome)
	tracker.step(start.Add(time.Hour))
	expectSent(t, conn, testHome)
}

func TestRoamingStaysHome(t *testing.T) {
	tracker, _, start := newTestTracker("first", "second")
	tracker.observeAt(start, "first", "wlan0", []string{testMAC})
	tracker.observeAt(start.Add(5*time.Second), "second", "wlan0", []string{testMAC})
	tracker.observeAt(start.Add(50*time.Second), "first", "wlan0", nil)
	expectState(t, tracker, start.Add(50*time.Second), stateHome)
}

func TestUnknownSourceIsIgnored(t *testing.T) {
	tracker, _, start := newTestTracker("ap")
	tracker.observeAt(start, "ap", "wlan9", []string{testMAC})
	expectState(t, tracker, start, "")
}

func TestStateIsRepublished(t *testing.T) {
	tracker, conn, start := newTestTracker("ap")
	tracker.observeAt(start, "ap", "wlan0", []string{testMAC})
	tracker.step(start)
	expectSent(t, conn, testDiscovery, testHome)
	tracker.step(start.Add(59 * time.Second))
	expectSent(t, conn)
	tracker.step(start.Add(60 * time.Second))
	expectSent(t, conn, testHome)
}

func TestReconnectSendsEverythingAgain(t *testing.T) {
	tracker, conn, start := newTestTracker("ap")
	tracker.observeAt(start, "ap", "wlan0", []string{testMAC})
	tracker.step(start)
	conn.take()
	conn.up = false
	tracker.step(start.Add(11 * time.Second))
	expectSent(t, conn, testDiscovery, testHome)
}

func TestBrokerOutageSendsOnlyCurrentState(t *testing.T) {
	tracker, conn, start := newTestTracker("ap")
	conn.connectErr = errors.New("connection refused")
	tracker.observeAt(start, "ap", "wlan0", []string{testMAC})
	tracker.step(start)
	tracker.step(start.Add(5 * time.Second)) // within the retry interval
	if conn.connects != 1 {
		t.Fatalf("connect attempts = %d, want 1", conn.connects)
	}
	tracker.observeAt(start.Add(30*time.Second), "ap", "wlan0", nil)
	conn.connectErr = nil
	tracker.step(start.Add(30 * time.Second))
	expectSent(t, conn, testDiscovery, testNotHome)
}

func TestFailedPublishIsRetriedOnNewConnection(t *testing.T) {
	tracker, conn, start := newTestTracker("ap")
	conn.publishErr = errors.New("timed out")
	tracker.observeAt(start, "ap", "wlan0", []string{testMAC})
	tracker.step(start)
	if conn.up || conn.closedCount != 1 {
		t.Fatal("connection was not closed after a failed publish")
	}
	conn.publishErr = nil
	tracker.step(start.Add(mqttRetryInterval))
	expectSent(t, conn, testDiscovery, testHome)
}

func TestLateConnectionSendsEverything(t *testing.T) {
	tracker, conn, start := newTestTracker("ap")
	tracker.observeAt(start, "ap", "wlan0", []string{testMAC})
	tracker.step(start)
	conn.take()
	conn.up = false
	conn.connectErr = errors.New("timed out")
	tracker.step(start.Add(11 * time.Second))
	conn.up = true // the attempt succeeded after it was given up
	tracker.step(start.Add(12 * time.Second))
	expectSent(t, conn, testDiscovery, testHome)
}

func TestNilTrackerIsDisabled(t *testing.T) {
	var tracker *PresenceTracker
	tracker.Observe("ap", "wlan0", []string{testMAC})
	tracker.Run()
}

func TestNewPresenceTrackerValidatesStations(t *testing.T) {
	mqttConfig := MQTTConfig{Broker: "tcp://192.0.2.1:1883"}
	presence := PresenceConfig{
		Devices:               []PresenceDevice{{MAC: testMAC}, {MAC: "AA:BB:CC:DD:EE:FF"}},
		StationTimeoutSeconds: 10,
	}
	ap := StationConfig{ID: "ap", Ifaces: []string{"wlan0"}}
	for name, stations := range map[string][]StationConfig{
		"duplicate id":  {ap, ap},
		"no interfaces": {{ID: "ap"}},
		"no stations":   nil,
	} {
		if _, err := NewPresenceTracker(mqttConfig, presence, stations, time.Second); err == nil {
			t.Errorf("%s: no error", name)
		}
	}

	// Must not need a reachable broker.
	tracker, err := NewPresenceTracker(mqttConfig, presence, []StationConfig{ap}, 15*time.Second)
	if err != nil {
		t.Fatalf("NewPresenceTracker returned error: %v", err)
	}
	if len(tracker.devices) != 1 || len(tracker.discovery) != 1 {
		t.Errorf("devices = %d, discovery messages = %d, want 1 each", len(tracker.devices), len(tracker.discovery))
	}
	if tracker.stationTimeout != 45*time.Second {
		t.Errorf("station timeout = %s, want three poll intervals", tracker.stationTimeout)
	}
}

func TestParseAssocList(t *testing.T) {
	if clients, err := parseAssocList(map[string]interface{}{"results": []interface{}{}}); err != nil || len(clients) != 0 {
		t.Errorf("empty list: clients = %v, err = %v", clients, err)
	}
	entry := func(fields map[string]interface{}) map[string]interface{} {
		return map[string]interface{}{"results": []interface{}{fields}}
	}
	// An unexpected field must not hide the client.
	clients, err := parseAssocList(entry(map[string]interface{}{"signal": "weak", "mac": testMAC}))
	if err != nil || len(clients) != 1 || clients[0].Mac != testMAC {
		t.Errorf("odd field: clients = %v, err = %v", clients, err)
	}
	for name, reply := range map[string]map[string]interface{}{
		"no results": {},
		"malformed":  {"results": "x"},
		"no mac":     entry(map[string]interface{}{"signal": -50}),
	} {
		if _, err := parseAssocList(reply); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestDiscoveryConfigsShareOneDevice(t *testing.T) {
	devices := []PresenceDevice{
		{Name: "Alice phone", MAC: "aa:bb:cc:dd:ee:ff"},
		{Name: "Bob phone", MAC: "11:22:33:44:55:66"},
	}
	var sharedIdentifiers []string
	for _, device := range devices {
		payload, err := json.Marshal(newMQTTDiscoveryConfig(device, "openwrt/presence/"+device.MAC+"/state", "test_installation"))
		if err != nil {
			t.Fatalf("marshal discovery config: %v", err)
		}

		var config mqttDiscoveryConfig
		if err := json.Unmarshal(payload, &config); err != nil {
			t.Fatalf("unmarshal discovery config: %v", err)
		}
		if len(config.Device.Identifiers) != 1 {
			t.Fatalf("device identifiers = %v, want one shared identifier", config.Device.Identifiers)
		}
		if config.Device.Identifiers[0] != "test_installation" {
			t.Fatalf("device identifier = %q, want configured prefix", config.Device.Identifiers[0])
		}
		if !strings.HasPrefix(config.UniqueID, "test_installation_") {
			t.Fatalf("entity unique ID = %q, want configured prefix", config.UniqueID)
		}
		if sharedIdentifiers == nil {
			sharedIdentifiers = config.Device.Identifiers
			continue
		}
		if config.Device.Identifiers[0] != sharedIdentifiers[0] {
			t.Fatalf("device identifiers differ: %v and %v", sharedIdentifiers, config.Device.Identifiers)
		}
	}
}

func TestNormalizeMAC(t *testing.T) {
	for _, input := range []string{"AA:BB:CC:DD:EE:FF", "aa:bb:cc:dd:ee:ff"} {
		mac, err := normalizeMAC(input)
		if err != nil {
			t.Fatalf("normalizeMAC(%q) returned error: %v", input, err)
		}
		if mac != "aa:bb:cc:dd:ee:ff" {
			t.Fatalf("normalizeMAC(%q) = %q, want %q", input, mac, "aa:bb:cc:dd:ee:ff")
		}
	}
}

func TestLoadConfigPresenceAndMQTT(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stations.yaml")
	configYAML := []byte(`
stations:
  - id: living-room
    ifaces: [wlan0]
presence:
  devices:
    - name: Phone
      mac: AA:BB:CC:DD:EE:FF
  not_home_delay_seconds: 45
mqtt:
  broker: tcp://localhost:1883
  discovery_id_prefix: home_network
`)
	if err := os.WriteFile(path, configYAML, 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	config, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig returned error: %v", err)
	}
	if config.Presence.Devices[0].MAC != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("configured MAC = %q, want normalized MAC", config.Presence.Devices[0].MAC)
	}
	if config.MQTT.Broker != "tcp://localhost:1883" {
		t.Fatalf("MQTT broker = %q, want tcp://localhost:1883", config.MQTT.Broker)
	}
	if config.MQTT.DiscoveryIDPrefix != "home_network" {
		t.Fatalf("MQTT discovery ID prefix = %q, want home_network", config.MQTT.DiscoveryIDPrefix)
	}
	if config.Presence.StationTimeoutSeconds != 300 || config.Presence.RepublishIntervalSeconds != 60 {
		t.Fatalf("unexpected presence defaults: %+v", config.Presence)
	}
	if config.Presence.NotHomeDelaySeconds != 45 {
		t.Fatalf("not_home delay = %d, want 45 seconds", config.Presence.NotHomeDelaySeconds)
	}
}

func TestLoadConfigRequiresMQTTBrokerForPresence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stations.yaml")
	configYAML := []byte(`
presence:
  devices:
    - mac: "aa:bb:cc:dd:ee:ff"
`)
	if err := os.WriteFile(path, configYAML, 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	if _, err := LoadConfig(path); err == nil {
		t.Fatal("LoadConfig succeeded without mqtt.broker")
	}
}
