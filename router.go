package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// statusRecorder captures the HTTP status code written by a handler.
type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (r *statusRecorder) WriteHeader(code int) {
	if r.wroteHeader {
		return
	}
	r.wroteHeader = true
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	return r.ResponseWriter.Write(p)
}

// Flush forwards http.Flusher to the underlying ResponseWriter for SSE streaming.
func (r *statusRecorder) Flush() {
	if !r.wroteHeader {
		r.WriteHeader(http.StatusOK)
	}
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	s.handleInference(w, r, APIChat)
}

func (s *Server) handleResponses(w http.ResponseWriter, r *http.Request) {
	s.handleInference(w, r, APIResponses)
}

func (s *Server) handleInference(w http.ResponseWriter, r *http.Request, kind APIKind) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "use POST")
		return
	}
	startTime := time.Now()
	requestID := requestIDFromRequest(r)
	r = withRequestID(r, requestID)
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}

	body, err := readJSONBody(rec, r, s.cfg.Server.MaxRequestBodyBytes)
	if err != nil {
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			writeError(rec, http.StatusRequestTimeout, "request_timeout", "request body read deadline exceeded")
			return
		}
		writeError(rec, http.StatusBadRequest, "invalid_json", err.Error())
		return
	}
	model := strings.TrimSpace(getString(body, "model"))
	if model == "" {
		writeError(rec, http.StatusBadRequest, "missing_model", "request.model is required")
		return
	}

	// Admission and a private scheduling ID cover judge, answer, retry and listeners.
	if _, err := s.admission.Acquire(r.Context(), requestID, "", model); err != nil {
		writeError(rec, 429, "admission_rejected", err.Error())
		return
	}
	defer s.admission.Release("", model)
	scheduleKey := randomID("sched_")
	s.scheduler.AcquireRequest(scheduleKey, 32)
	defer s.scheduler.ReleaseRequest(scheduleKey)
	r = r.WithContext(context.WithValue(r.Context(), scheduleCtxKey{}, scheduleKey))
	rec.Header().Set("x-request-id", requestID)

	s.emitEvent(NewRequestEvent(requestID, "started", "", model))

	defer func() {
		completed := NewRequestEvent(requestID, "completed", "", model)
		completed.RequestTotalMS = time.Since(startTime).Milliseconds()
		completed.FinalStatus = rec.status
		completed.FinalTarget = rec.Header().Get("x-xrouter-target")
		completed.RouteID = rec.Header().Get("x-xrouter-route")
		if rec.status >= 400 {
			completed.Phase = "failed"
		}
		s.emitEvent(completed)
	}()

	decision, err := s.resolve(model, body, kind, r)
	if err != nil {
		evt := NewRequestEvent(requestID, "failed", "", model)
		evt.Error = &TypedError{Code: "route_error", Message: err.Error(), Type: "validation"}
		s.emitEvent(evt)
		writeError(rec, http.StatusBadRequest, "route_error", err.Error())
		return
	}
	decision.RequestID = requestID
	rec.Header().Set("x-xrouter-route", decision.RouteName)
	event := NewDecisionEvent(requestID, decision.RouteName, model)
	event.CandidatesOut = append([]string(nil), decision.TargetNames...)
	if len(decision.TargetNames) > 0 {
		event.SelectedTarget = decision.TargetNames[0]
	}
	event.Complexity = decision.Complexity
	event.JudgeEnabled = decision.Route.Judge.Enabled
	s.emitEvent(event)

	if decision.Controls.DryRun {
		s.writeDryRun(rec, decision)
		return
	}
	if kind == APIResponses {
		switch decision.Route.Type {
		case "moa":
			s.handleMoAResponses(rec, r, body, decision)
		case "mov":
			s.handleMoVResponses(rec, r, body, decision)
		default:
			s.handleResponsesDirectLike(rec, r, body, decision)
		}
		return
	}
	switch decision.Route.Type {
	case "moa":
		s.handleMoAChat(rec, r, body, decision)
	case "mov":
		s.handleMoVChat(rec, r, body, decision)
	default:
		s.handleDirectLike(rec, r, body, decision, kind)
	}
}

func (s *Server) resolve(model string, body map[string]any, kind APIKind, r *http.Request) (RouteDecision, error) {
	controls, err := s.controlsFromRequest(r, body)
	if err != nil {
		return RouteDecision{}, err
	}
	return s.resolveWithControls(model, body, kind, r, controls)
}
func (s *Server) resolveWithControls(model string, body map[string]any, kind APIKind, r *http.Request, controls XRouterControls) (RouteDecision, error) {
	lookup := model
	if controls.Route != "" {
		lookup = controls.Route
	}
	complexity := estimateComplexity(body, kind)

	if controls.Target != "" && (controls.Mode == "" || controls.Mode == "direct" || controls.Mode == "bypass") {
		if err := s.validateRuntimeTargetRefs([]string{controls.Target}, "request override target"); err != nil {
			return RouteDecision{}, err
		}
		route := RouteConfig{Type: "direct", Kind: "direct", Target: controls.Target, MultiModel: "never", StickyTTLSeconds: 300}
		return RouteDecision{PublicModel: model, RouteName: lookupOrModel(controls.Route, model), Route: route, TargetNames: []string{controls.Target}, IsVirtual: true, Controls: controls, Complexity: complexity}, nil
	}
	if len(controls.Targets) > 0 && (controls.Mode == "" || controls.Mode == "direct" || controls.Mode == "bypass") {
		if err := s.validateRuntimeTargetRefs(controls.Targets, "request override targets"); err != nil {
			return RouteDecision{}, err
		}
		route := RouteConfig{Type: "direct", Kind: "direct", Target: controls.Targets[0], MultiModel: "never", StickyTTLSeconds: 300}
		return RouteDecision{PublicModel: model, RouteName: lookupOrModel(controls.Route, model), Route: route, TargetNames: uniqueStrings(controls.Targets), IsVirtual: true, Controls: controls, Complexity: complexity}, nil
	}

	if configured, routeName, ok := s.resolveRouteByModelID(lookup); ok {
		return s.materializeRouteDecision(model, routeName, configured, body, kind, r, controls, complexity)
	}

	if _, ok := s.configuredTargetByName(lookup); ok {
		return RouteDecision{
			PublicModel: model,
			RouteName:   lookup,
			Route:       RouteConfig{Type: "direct", Kind: "direct", Target: lookup, MultiModel: "never", StickyTTLSeconds: 300},
			TargetNames: []string{lookup},
			IsVirtual:   false,
			Controls:    controls,
			Complexity:  complexity,
		}, nil
	}

	if _, configured := s.cfg.Targets[lookup]; configured {
		return RouteDecision{}, fmt.Errorf("target %q is disabled or unavailable", lookup)
	}

	if s.cfg.Routing.DefaultRoute != "" {
		if configured, ok := s.cfg.Routes[s.cfg.Routing.DefaultRoute]; ok {
			return s.materializeRouteDecision(model, s.cfg.Routing.DefaultRoute, configured, body, kind, r, controls, complexity)
		}
	}

	switch normalizeUnknownModelPolicy(s.cfg.Routing.UnknownModelPolicy) {
	case "passthrough_openrouter":
		if _, ok := s.passthroughTarget(lookup, "openrouter"); !ok {
			return RouteDecision{}, fmt.Errorf("unknown model or route %q: passthrough_openrouter requires configured provider %q", lookup, "openrouter")
		}
		return RouteDecision{PublicModel: model, RouteName: lookup, Route: RouteConfig{Type: "direct", Kind: "direct", Target: lookup, MultiModel: "never", StickyTTLSeconds: 300}, TargetNames: []string{lookup}, IsVirtual: false, Controls: controls, Complexity: complexity}, nil
	case "passthrough_openai":
		if _, ok := s.passthroughTarget(lookup, "openai"); !ok {
			return RouteDecision{}, fmt.Errorf("unknown model or route %q: passthrough_openai requires configured provider %q", lookup, "openai")
		}
		return RouteDecision{PublicModel: model, RouteName: lookup, Route: RouteConfig{Type: "direct", Kind: "direct", Target: lookup, MultiModel: "never", StickyTTLSeconds: 300}, TargetNames: []string{lookup}, IsVirtual: false, Controls: controls, Complexity: complexity}, nil
	default:
		return RouteDecision{}, fmt.Errorf("unknown model or route %q", lookup)
	}
}

func normalizeUnknownModelPolicy(policy string) string {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "passthrough_openrouter", "openrouter":
		return "passthrough_openrouter"
	case "passthrough_openai", "openai", "passthrough":
		return "passthrough_openai"
	default:
		return "reject"
	}
}

func (s *Server) resolveRouteByModelID(modelID string) (RouteConfig, string, bool) {
	return ResolveRouteFromConfig(s.cfg.Routes, modelID)
}

// ResolveRouteFromConfig is the single deterministic route resolver.
// It uses exact match → longest prefix → stable name tie-break.
func ResolveRouteFromConfig(routes map[string]RouteConfig, modelID string) (RouteConfig, string, bool) {
	// Exact match first.
	if configured, ok := routes[modelID]; ok {
		return configured, modelID, true
	}
	bestName := ""
	bestLen := -1
	var best RouteConfig
	for name, route := range routes {
		longest := -1
		for _, prefix := range route.MatchPrefixes {
			prefix = strings.TrimSpace(prefix)
			if prefix != "" && strings.HasPrefix(modelID, prefix) && len(prefix) > longest {
				longest = len(prefix)
			}
		}
		if strings.HasSuffix(name, "*") {
			prefix := strings.TrimSpace(strings.TrimSuffix(name, "*"))
			if prefix != "" && strings.HasPrefix(modelID, prefix) && len(prefix) > longest {
				longest = len(prefix)
			}
		}
		// Explicit tie-breaking makes map iteration order irrelevant. Empty
		// names retain the old resolver's non-selectable sentinel behavior.
		if longest > bestLen || (longest >= 0 && longest == bestLen && name != "" && (bestName == "" || name < bestName)) {
			bestLen, bestName, best = longest, name, route
		}
	}
	if bestName != "" {
		return best, bestName, true
	}
	return RouteConfig{}, "", false
}

func (s *Server) materializeRouteDecision(model, routeName string, configured RouteConfig, body map[string]any, kind APIKind, r *http.Request, controls XRouterControls, complexity float64) (RouteDecision, error) {
	route := applyControlsToRoute(configured, controls)
	route.Type = normalizeRouteKind(route.Type)
	route.Kind = route.Type
	decision := RouteDecision{PublicModel: model, RouteName: routeName, Route: route, IsVirtual: true, Controls: controls, Complexity: complexity}
	if err := s.validateControlsRuntimeTargetRefs(controls); err != nil {
		return decision, err
	}
	if err := s.validateRouteRuntimeTargetRefs(routeName, route); err != nil {
		return decision, err
	}
	switch route.Type {
	case "direct":
		if route.Target == "" {
			candidates := s.withoutDisabledTargets(route.Candidates)
			if len(candidates) == 0 {
				candidates = s.withoutDisabledTargets(route.Fallbacks)
			}
			if len(candidates) > 0 {
				route.Target = candidates[0]
				decision.Route = route
			} else {
				return decision, fmt.Errorf("direct route %q missing target", routeName)
			}
		}
		decision.TargetNames = s.withoutDisabledTargets(append([]string{route.Target}, route.Fallbacks...))
	case "auto":
		if s.shouldUseMoA(route, controls, complexity) && (route.MultiModel != "auto" || multiModelRequestCompatible(body, kind)) {
			moaRoute, rn, err := s.moaRouteForAuto(routeName, route, controls)
			if err != nil {
				return decision, err
			}
			if moaRoute.Type == "moa" || moaRoute.Type == "mov" {
				if err := s.validateRouteRuntimeTargetRefs(rn, moaRoute); err != nil {
					return decision, err
				}
				decision.Route = moaRoute
				decision.RouteName = rn
				if moaRoute.Type == "mov" {
					decision.TargetNames = movPrimaryTargets(moaRoute)
				} else {
					decision.TargetNames = uniqueStrings(append([]string{moaRoute.Aggregator}, moaRoute.Fallbacks...))
				}
				return decision, nil
			}
		}
		sid := sessionIDWithControls(r, body, controls)
		decision.TargetNames = s.routeCandidates(route, body, kind, sid, r, controls)
	case "moa":
		if route.Aggregator == "" || len(route.References) == 0 {
			return decision, fmt.Errorf("moa route %q requires aggregator and references", routeName)
		}
		decision.TargetNames = append([]string{route.Aggregator}, route.Fallbacks...)
	case "mov":
		if route.Flow == "" {
			route.Flow = "parallel_synthesize_v1"
		}
		decision.Route = route
		decision.TargetNames = movPrimaryTargets(route)
	case "passthrough":
		if _, ok := s.targetByName(model); !ok {
			return decision, fmt.Errorf("passthrough route %q cannot target model %q under unknown_model_policy=%q", routeName, model, normalizeUnknownModelPolicy(s.cfg.Routing.UnknownModelPolicy))
		}
		decision.Route = RouteConfig{Type: "direct", Kind: "direct", Target: model, MultiModel: "never", StickyTTLSeconds: 300}
		decision.TargetNames = []string{model}
	default:
		return decision, fmt.Errorf("unsupported route type %q", route.Type)
	}
	decision.TargetNames = uniqueStrings(decision.TargetNames)
	if len(decision.TargetNames) == 0 && decision.Route.Type != "moa" && decision.Route.Type != "mov" {
		return decision, fmt.Errorf("route %q has no usable candidates", routeName)
	}
	return decision, nil
}

func (s *Server) validateControlsRuntimeTargetRefs(controls XRouterControls) error {
	checks := []struct {
		names   []string
		context string
	}{
		{[]string{controls.Target}, "request override target"},
		{controls.Targets, "request override targets"},
		{controls.Candidates, "request override candidates"},
		{controls.References, "request override references"},
		{[]string{controls.Aggregator}, "request override aggregator"},
		{controls.ShadowTargets, "request override shadow_targets"},
		{controls.ListenerTargets, "request override listener_targets"},
	}
	for _, check := range checks {
		if err := s.validateRuntimeTargetRefs(check.names, check.context); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) validateRouteRuntimeTargetRefs(routeName string, route RouteConfig) error {
	validateChoices := s.validateRuntimeTargetRefs
	if route.Type == "direct" || route.Type == "auto" {
		// 禁用是可用性状态，不是坏引用；其他 flow 的必需角色校验保持不变。
		validateChoices = func(names []string, context string) error {
			return s.validateRuntimeTargetRefs(s.withoutDisabledTargets(names), context)
		}
	}
	if err := validateChoices([]string{route.Target}, fmt.Sprintf("route %q target", routeName)); err != nil {
		return err
	}
	if err := validateChoices(route.Candidates, fmt.Sprintf("route %q candidates", routeName)); err != nil {
		return err
	}
	if err := validateChoices(route.Fallbacks, fmt.Sprintf("route %q fallbacks", routeName)); err != nil {
		return err
	}
	checks := []struct {
		names   []string
		context string
	}{
		{route.References, fmt.Sprintf("route %q references", routeName)},
		{[]string{route.Aggregator}, fmt.Sprintf("route %q aggregator", routeName)},
		{route.ShadowTargets, fmt.Sprintf("route %q shadow_targets", routeName)},
		{route.Race.Targets, fmt.Sprintf("route %q race.targets", routeName)},
	}
	for _, check := range checks {
		if err := s.validateRuntimeTargetRefs(check.names, check.context); err != nil {
			return err
		}
	}
	if route.Judge.Enabled {
		if err := s.validateRuntimeTargetRefs([]string{route.Judge.Target}, fmt.Sprintf("route %q judge.target", routeName)); err != nil {
			return err
		}
		if err := s.validateRuntimeTargetRefs(route.Judge.Candidates, fmt.Sprintf("route %q judge.candidates", routeName)); err != nil {
			return err
		}
	}
	for i, listener := range route.SerialListeners {
		if err := s.validateRuntimeTargetRefs([]string{listener.Target}, fmt.Sprintf("route %q serial_listeners[%d].target", routeName, i)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) withoutDisabledTargets(names []string) []string {
	out := make([]string, 0, len(names))
	for _, name := range uniqueStrings(names) {
		if target, configured := s.cfg.Targets[name]; configured {
			if account, ok := s.cfg.Accounts[target.Account]; ok && !boolPtrValue(account.Enabled, true) {
				continue
			}
		}
		out = append(out, name)
	}
	return out
}

func (s *Server) validateRuntimeTargetRefs(names []string, context string) error {
	for _, name := range uniqueStrings(names) {
		if _, ok := s.targetByName(name); !ok {
			return fmt.Errorf("%s references unknown or disallowed target %q", context, name)
		}
	}
	return nil
}

func lookupOrModel(lookup, model string) string {
	if strings.TrimSpace(lookup) != "" {
		return strings.TrimSpace(lookup)
	}
	return model
}

func (s *Server) shouldUseMoA(route RouteConfig, controls XRouterControls, complexity float64) bool {
	if controls.Mode == "moa" || controls.Mode == "mov" {
		return true
	}
	policy := route.MultiModel
	if controls.MultiModel != "" {
		policy = controls.MultiModel
	}
	policy = normalizeMultiModel(policy)
	switch policy {
	case "always":
		return true
	case "auto":
		threshold := route.MoAComplexityThreshold
		if threshold <= 0 {
			threshold = 0.62
		}
		return complexity >= threshold
	default:
		return false
	}
}

// 可选升级不能破坏原单模型请求的兼容性；显式多模型仍返回协议错误。
func multiModelRequestCompatible(body map[string]any, kind APIKind) bool {
	if getBool(body, "stream") {
		return false
	}
	if kind == APIResponses {
		if responsesRequiresNativeState(body) {
			return false
		}
		_, err := responsesToChatBody(body)
		return err == nil
	}
	return true
}

func (s *Server) moaRouteForAuto(autoRouteName string, route RouteConfig, controls XRouterControls) (RouteConfig, string, error) {
	// 入口 mode 已由 Auto 消费，不能再把升级后的 MoA/MoV 改回 Auto。
	controls.Mode = ""
	if route.MoARoute != "" {
		moa, ok := s.cfg.Routes[route.MoARoute]
		if !ok {
			return RouteConfig{}, autoRouteName, fmt.Errorf("auto route %q references missing moa_route %q", autoRouteName, route.MoARoute)
		}
		moa = applyControlsToRoute(moa, controls)
		moa.Type = normalizeRouteKind(moa.Type)
		// Preserve operational listeners from the auto route unless the MoA route overrides them.
		if len(moa.ShadowTargets) == 0 {
			moa.ShadowTargets = route.ShadowTargets
		}
		if len(moa.SerialListeners) == 0 {
			moa.SerialListeners = route.SerialListeners
		}
		if moa.Aggregator == "" || len(moa.References) == 0 {
			return RouteConfig{}, route.MoARoute, fmt.Errorf("moa_route %q requires aggregator and references", route.MoARoute)
		}
		return moa, route.MoARoute, nil
	}
	moa := route
	moa.Type = "moa"
	moa.Kind = "moa"
	moa = applyControlsToRoute(moa, controls)
	if moa.Aggregator == "" || len(moa.References) == 0 {
		return RouteConfig{Type: "auto"}, autoRouteName, nil
	}
	return moa, autoRouteName + "#moa", nil
}

func (s *Server) handleDirectLike(w http.ResponseWriter, r *http.Request, body map[string]any, decision RouteDecision, kind APIKind) {
	stream := getBool(body, "stream")
	sid := sessionIDWithControls(r, body, decision.Controls)

	if stream {
		s.handleStreamWithFallback(w, r, body, decision, kind, sid)
		return
	}

	// Execute the already-resolved order without a second routing decision.
	result := s.callWithFallback(r.Context(), body, decision, kind, r)
	if result.Err != nil && result.Status == 0 {
		writeError(w, http.StatusBadGateway, "upstream_error", result.Err.Error())
		return
	}
	if result.Status >= 200 && result.Status < 300 {
		s.launchShadowCalls(r, body, decision, kind, result.TargetName)
		result = s.runSerialListeners(r.Context(), r, body, decision, kind, result)
		if sid != "" && strings.HasPrefix(decision.Route.Type, "auto") {
			s.sticky.Set(sid, result.TargetName, time.Duration(decision.Route.StickyTTLSeconds)*time.Second)
		}
	}
	s.writeUpstreamResult(w, decision, result)
}

func (s *Server) handleStreamWithFallback(w http.ResponseWriter, r *http.Request, body map[string]any, decision RouteDecision, kind APIKind, sid string) {
	if len(decision.TargetNames) > 0 {
		s.launchShadowCalls(r, body, decision, kind, decision.TargetNames[0])
	}
	var last UpstreamResult
	for _, targetName := range decision.TargetNames {
		res := s.streamTarget(r.Context(), w, targetName, kind, body, r)
		s.metrics.RecordResult(r.Context(), decision.RouteName, targetName, res)
		last = res
		if res.Wrote {
			if res.Err == nil && res.Status >= 200 && res.Status < 300 && sid != "" && decision.Route.Type == "auto" {
				s.sticky.Set(sid, targetName, time.Duration(decision.Route.StickyTTLSeconds)*time.Second)
			}
			return
		}
		if res.Err == nil && res.Status >= 200 && res.Status < 300 {
			if sid != "" && decision.Route.Type == "auto" {
				s.sticky.Set(sid, targetName, time.Duration(decision.Route.StickyTTLSeconds)*time.Second)
			}
			return
		}
		if res.Status > 0 && !retryableStatus(res.Status) {
			break
		}
	}
	if last.Body != nil && last.Status > 0 {
		s.writeUpstreamResult(w, decision, last)
		return
	}
	if last.Err != nil {
		writeError(w, http.StatusBadGateway, "upstream_error", last.Err.Error())
		return
	}
	writeError(w, http.StatusBadGateway, "upstream_error", "all upstreams failed")
}

func (s *Server) callWithFallback(ctx context.Context, body map[string]any, d RouteDecision, kind APIKind, incoming *http.Request) UpstreamResult {
	plan := s.planner.CompileResolvedPlan(d)
	s.emitEvent(s.planner.buildPlanEvent(PlanRequest{RequestID: requestIDFromContext(incoming)}, plan))
	result := s.executor.Execute(ctx, plan, body, kind, incoming, ExecModeNormal)
	if result.FinalResult == nil {
		return UpstreamResult{Err: result.Err}
	}
	res := *result.FinalResult
	if res.Err == nil && res.Status >= 200 && res.Status < 300 {
		s.updatePrefixCache(body, d, kind, res)
	}
	return res
}

func (s *Server) writeUpstreamResult(w http.ResponseWriter, decision RouteDecision, result UpstreamResult) {
	if result.Status < 100 || result.Status > 599 {
		writeError(w, 502, "upstream_error", "no valid upstream response")
		return
	}
	for k, v := range result.Headers {
		if isHopByHopHeader(k) {
			continue
		}
		w.Header().Set(k, v)
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.Header().Set("x-xrouter-route", decision.RouteName)
	w.Header().Set("x-xrouter-target", result.TargetName)
	w.Header().Set("x-xrouter-upstream-model", result.Target.Model)
	w.Header().Set("x-xrouter-execution-type", decision.Route.Type)
	w.Header().Set("x-xrouter-complexity", fmt.Sprintf("%.3f", decision.Complexity))
	body := result.Body
	if decision.Controls.Explain && result.Status >= 200 && result.Status < 300 {
		body = attachXRouterMetadata(body, map[string]any{
			"route":          decision.RouteName,
			"target":         result.TargetName,
			"upstream_model": result.Target.Model,
			"execution_type": decision.Route.Type,
			"complexity":     decision.Complexity,
			"targets":        decision.TargetNames,
		})
	}
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(result.Status)
	_, _ = w.Write(body)
}

func addXRouterBodyMetadata(raw []byte, route, target, upstreamModel string) []byte {
	return attachXRouterMetadata(raw, map[string]any{"route": route, "target": target, "upstream_model": upstreamModel})
}

func (s *Server) updatePrefixCache(body map[string]any, decision RouteDecision, kind APIKind, res UpstreamResult) {
	if res.TargetName == "" || s.prefixBK == nil || !s.prefixBK.Enabled(decision.Route, decision.Controls) {
		return
	}
	if !boolPtrValue(s.cfg.PrefixCache.UpdateFromUsage, true) {
		return
	}
	key, ok := s.prefixBK.PrefixKey(body, kind, decision.Route, decision.Controls)
	if !ok {
		return
	}
	s.prefixBK.Touch(key, res.TargetName, res.Target, extractCachedTokens(res.Body))
}

func (s *Server) writeDryRun(w http.ResponseWriter, decision RouteDecision) {
	writeJSON(w, http.StatusOK, map[string]any{
		"object":     "xrouter.route_decision",
		"model":      decision.PublicModel,
		"route":      decision.RouteName,
		"type":       decision.Route.Type,
		"flow":       decision.Route.Flow,
		"complexity": decision.Complexity,
		"targets":    decision.TargetNames,
		"is_virtual": decision.IsVirtual,
	})
}
