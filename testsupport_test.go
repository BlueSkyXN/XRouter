package main

import "strings"

// testsupport_test.go 提供测试辅助函数，用于构造六层模型的 Config

// testConfigWithUpstream 创建一个连接到指定 upstream URL 的测试配置
func testConfigWithUpstream(upstreamURL string, targetModels map[string]string) Config {
	cfg := Config{
		Providers: map[string]ProviderSpec{
			"p": {Kind: "test", Adapter: "test_v1", Protocols: []string{"chat", "responses"}},
		},
		Accounts: map[string]UpstreamAccountSpec{
			"p-main": {Provider: "p", BaseURL: upstreamURL, Credential: CredentialRef{Value: "test-key"}, Priority: 100, Weight: 100},
		},
		Models:  make(map[string]ModelSpec),
		Targets: make(map[string]TargetSpec),
		Pools:   make(map[string]PoolSpec),
		Routes:  make(map[string]RouteConfig),
	}

	for targetName, modelName := range targetModels {
		cfg.Models[modelName] = ModelSpec{
			Family:            "test",
			Capabilities:      ModelCapabilitySpec{Chat: true, Responses: true, Tools: true, Vision: true, JSON: true},
			Quality:           0.5,
			Reliability:       0.95,
			LatencyMS:         1000,
			CacheSupportScore: 0.5,
		}
		cfg.Targets[targetName] = TargetSpec{
			Model:         modelName,
			Account:       "p-main",
			UpstreamModel: modelName,
			Protocol:      "chat",
			Pricing:       PricingSpec{CostIn: 1.0, CostOut: 3.0},
		}
	}

	cfg.applyDefaults()
	cfg.Runtime = cfg.Resolve()
	return cfg
}

// minimalTestConfig 创建一个最小化的测试配置，包含指定的 targets 和 routes
func minimalTestConfig(targets map[string]ResolvedTarget, routes map[string]RouteConfig) Config {
	cfg := Config{
		Providers: make(map[string]ProviderSpec),
		Accounts:  make(map[string]UpstreamAccountSpec),
		Models:    make(map[string]ModelSpec),
		Targets:   make(map[string]TargetSpec),
		Pools:     make(map[string]PoolSpec),
		Routes:    routes,
	}

	// 从 ResolvedTarget 反推 spec 类型
	for targetID, resolved := range targets {
		// 确保 Provider 存在
		if _, ok := cfg.Providers[resolved.Provider]; !ok {
			cfg.Providers[resolved.Provider] = ProviderSpec{
				Kind:      resolved.Provider,
				Adapter:   "openai_http_v1",
				Protocols: []string{"chat", "responses"},
			}
		}

		// 确保 Account 存在
		accountID := resolved.AccountID
		if accountID == "" {
			accountID = resolved.Provider + "-main"
		}
		if _, ok := cfg.Accounts[accountID]; !ok {
			cfg.Accounts[accountID] = UpstreamAccountSpec{
				Provider:   resolved.Provider,
				BaseURL:    "https://api." + resolved.Provider + ".com/v1",
				Credential: CredentialRef{Env: strings.ToUpper(resolved.Provider) + "_API_KEY"},
				Priority:   100,
				Weight:     100,
			}
		}

		// 确保 Model 存在
		modelID := resolved.ModelID
		if modelID == "" {
			modelID = resolved.Model
		}
		if _, ok := cfg.Models[modelID]; !ok {
			cfg.Models[modelID] = ModelSpec{
				Family: modelID,
				Capabilities: ModelCapabilitySpec{
					Chat:      true,
					Responses: resolved.Capabilities.Responses,
					Tools:     resolved.Capabilities.Tools,
					Vision:    resolved.Capabilities.Vision,
					JSON:      resolved.Capabilities.JSON,
				},
				Quality:           resolved.Quality,
				Reliability:       resolved.Reliability,
				LatencyMS:         resolved.LatencyMS,
				CacheSupportScore: resolved.CacheSupportScore,
			}
		}

		// 创建 Target
		cfg.Targets[targetID] = TargetSpec{
			Model:         modelID,
			Account:       accountID,
			UpstreamModel: resolved.Model,
			Protocol:      resolved.Protocol,
			Pricing:       PricingSpec{CostIn: resolved.CostIn, CostOut: resolved.CostOut},
			Tags:          resolved.Tags,
			ExtraBody:     resolved.ExtraBody,
		}
	}

	cfg.applyDefaults()
	cfg.Runtime = cfg.Resolve()
	return cfg
}

// simpleTestTarget 创建一个简单的测试 target
func simpleTestTarget(name, provider, model string, quality float64) ResolvedTarget {
	return ResolvedTarget{
		Name:              name,
		Provider:          provider,
		Model:             model,
		AccountID:         provider + "-main",
		ModelID:           model,
		Protocol:          "chat",
		Quality:           quality,
		CostIn:            1.0,
		CostOut:           3.0,
		LatencyMS:         1000,
		Reliability:       0.95,
		CacheSupportScore: 0.5,
		Capabilities:      CapabilityConfig{Tools: true, Vision: true, JSON: true, Responses: true},
		Tags:              []string{"test"},
	}
}
