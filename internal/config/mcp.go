package config

import yaml "go.yaml.in/yaml/v3"

type MCPConfig struct {
	TrustedHosts []string `mapstructure:"trusted_hosts" json:"-"`
	Enabled      bool     `mapstructure:"enabled" json:"enabled"`
}

func UpdateMCPInFile(path string, cfg MCPConfig) error {
	return updateConfigInFile(path, func(root *yaml.Node) error {
		// The settings endpoint only owns the enabled switch.
		node := getMapValue(root, "mcp")
		if node == nil || node.Kind != yaml.MappingNode {
			node = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		}
		setMapBool(node, "enabled", cfg.Enabled)
		setMapNode(root, "mcp", node)
		return nil
	})
}
