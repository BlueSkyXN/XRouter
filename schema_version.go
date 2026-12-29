package main

import "encoding/json"

// Go 配置构造器生成当前格式；外部 JSON 仍由 StrictDecodeConfig 强制校验版本。
func (c Config) MarshalJSON() ([]byte, error) {
	type wire Config
	if c.SchemaVersion == "" {
		c.SchemaVersion = "xrouter/v1"
	}
	if c.Routes != nil {
		routes := make(map[string]RouteConfig, len(c.Routes))
		for id, route := range c.Routes {
			if normalizeRouteKind(firstNonEmpty(route.Kind, route.Type)) == "auto" && route.Algorithm == "" {
				route.Algorithm = twoStageVersion
			}
			routes[id] = route
		}
		c.Routes = routes
	}
	return json.Marshal(wire(c))
}
