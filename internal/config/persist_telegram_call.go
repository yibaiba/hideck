package config

import yaml "go.yaml.in/yaml/v3"

// UpdateTelegramCallInFile 写入 Telegram 通话（来电转接与外拨）的配置，不影响其他配置段。
func UpdateTelegramCallInFile(path string, call TelegramCallConfig) error {
	return updateConfigInFile(path, func(root *yaml.Node) error {
		node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		setMapBool(node, "enabled", call.Enabled)
		setMapInt(node, "api_id", call.APIID)
		setMapScalar(node, "api_hash", call.APIHash)
		setMapScalar(node, "target", call.Target)
		setMapScalar(node, "proxy", call.Proxy)
		devices := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, device := range call.Devices {
			devices.Content = append(devices.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: device})
		}
		setMapNode(node, "devices", devices)
		setMapInt(node, "ring_seconds", call.RingSeconds)
		setMapInt(node, "media_port", call.MediaPort)
		setMapScalar(node, "session_file", call.SessionFile)
		setMapBool(node, "dial_enabled", call.DialEnabled)
		setMapScalar(node, "dial_device", call.DialDevice)
		setMapBool(node, "simulation_enabled", call.SimulationEnabled)
		setMapNode(root, "telegram_call", node)
		return nil
	})
}
