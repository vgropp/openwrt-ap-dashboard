package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

type StationConfig struct {
	ID       string   `yaml:"id"`
	Name     string   `yaml:"name"`
	Host     string   `yaml:"host"`
	Port     int      `yaml:"port"`
	Username string   `yaml:"username"`
	Password string   `yaml:"password"`
	Ifaces   []string `yaml:"ifaces"`
}

type Config struct {
	Stations     []StationConfig `yaml:"stations"`
	PollInterval int             `yaml:"poll_interval"`
	Presence     PresenceConfig  `yaml:"presence"`
	MQTT         MQTTConfig      `yaml:"mqtt"`
}

type PresenceConfig struct {
	Devices             []PresenceDevice `yaml:"devices"`
	NotHomeDelaySeconds int              `yaml:"not_home_delay_seconds"`
	// How long an interface may stay silent before it is ignored.
	StationTimeoutSeconds int `yaml:"station_timeout_seconds"`
	// How often unchanged states are sent again.
	RepublishIntervalSeconds int `yaml:"republish_interval_seconds"`
}

type PresenceDevice struct {
	Name string `yaml:"name"`
	MAC  string `yaml:"mac"`
}

type MQTTConfig struct {
	Broker            string `yaml:"broker"`
	ClientID          string `yaml:"client_id"`
	Username          string `yaml:"username"`
	Password          string `yaml:"password"`
	TopicPrefix       string `yaml:"topic_prefix"`
	DiscoveryPrefix   string `yaml:"discovery_prefix"`
	DiscoveryIDPrefix string `yaml:"discovery_id_prefix"`
}

func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := yaml.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	if c.PollInterval == 0 {
		c.PollInterval = 15
	}
	for _, option := range []struct {
		name         string
		value        *int
		defaultValue int
	}{
		{"not_home_delay_seconds", &c.Presence.NotHomeDelaySeconds, 30},
		{"station_timeout_seconds", &c.Presence.StationTimeoutSeconds, 300},
		{"republish_interval_seconds", &c.Presence.RepublishIntervalSeconds, 60},
	} {
		if *option.value < 0 {
			return nil, fmt.Errorf("presence.%s must not be negative", option.name)
		}
		if *option.value == 0 {
			*option.value = option.defaultValue
		}
	}
	if len(c.Presence.Devices) > 0 && strings.TrimSpace(c.MQTT.Broker) == "" {
		return nil, fmt.Errorf("mqtt.broker is required when presence.devices are configured")
	}
	for i := range c.Presence.Devices {
		device := &c.Presence.Devices[i]
		mac, err := normalizeMAC(device.MAC)
		if err != nil {
			return nil, fmt.Errorf("presence.devices[%d].mac: %w", i, err)
		}
		device.MAC = mac
		if strings.TrimSpace(device.Name) == "" {
			device.Name = mac
		}
	}
	return &c, nil
}

const minTokenLength = 16

// apiToken reads BACKEND_API_TOKEN, or the file BACKEND_API_TOKEN_FILE names. A
// setting that yields no usable token is an error, so that a broken secret does not
// go unnoticed.
func apiToken(getenv func(string) string) (string, error) {
	token, file := getenv("BACKEND_API_TOKEN"), getenv("BACKEND_API_TOKEN_FILE")
	if token == "" && file == "" {
		return "", nil
	}
	if token != "" && file != "" {
		return "", errors.New("set BACKEND_API_TOKEN or BACKEND_API_TOKEN_FILE, not both")
	}
	if file != "" {
		data, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("BACKEND_API_TOKEN_FILE: %w", err)
		}
		token = string(data)
	}
	token = strings.TrimSpace(token)
	if len(token) < minTokenLength {
		return "", fmt.Errorf("the token needs at least %d characters", minTokenLength)
	}
	return token, nil
}
