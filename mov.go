package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

func movPrimaryTargets(route RouteConfig) []string {
	var out []string
	out = append(out, route.Target)
	out = append(out, route.Candidates...)
	out = append(out, route.References...)
	out = append(out, route.Aggregator)
	out = append(out, route.Fallbacks...)
	return uniqueStrings(out)
}

func (s *Server) handleMoVChat(w http.ResponseWriter, r *http.Request, body map[string]any, decision RouteDecision) {
	if getBool(body, "stream") {
		s.handleMoVStream(w, r, body, decision, APIChat)
		return
	}
	res, err := s.executeMoVChat(r.Context(), r, body, decision)
	if writeRequestDeadline(w, r) {
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "mov_error", err.Error())
		return
	}
	if res.Err != nil && res.Status == 0 {
		writeError(w, http.StatusBadGateway, "upstream_error", res.Err.Error())
		return
	}
	if res.Status >= 200 && res.Status < 300 {
		res.Body = addXRouterBodyMetadata(res.Body, decision.RouteName, res.TargetName, res.Target.Model)
		s.launchShadowCalls(r, body, decision, APIChat, res)
		res = s.runSerialListeners(r.Context(), r, body, decision, APIChat, res)
	}
	s.writeUpstreamResult(w, decision, res)
}

func (s *Server) handleMoVResponses(w http.ResponseWriter, r *http.Request, body map[string]any, decision RouteDecision) {
	if getBool(body, "stream") {
		s.handleMoVStream(w, r, body, decision, APIResponses)
		return
	}
	if decision.Route.Flow == "dual_path_tool_acting_v2" || decision.Route.Flow == "shadow_evaluation_v1" {
		primary := firstAvailable(decision.Route.Target, decision.Route.Candidates, []string{decision.Route.Aggregator})
		if primary != "" && s.supportsProtocol(primary, APIResponses) {
			decision.TargetNames = []string{primary}
			res := s.callWithFallback(r.Context(), body, decision, APIResponses, r)
			if writeRequestDeadline(w, r) {
				return
			}
			if res.Err != nil || res.Status < 200 || res.Status >= 300 {
				s.writeResponsesFailure(w, decision, res)
				return
			}
			s.launchShadowCalls(r, body, decision, APIResponses, res)
			res = s.runSerialListeners(r.Context(), r, body, decision, APIResponses, res)
			s.writeUpstreamResult(w, decision, res)
			return
		}
	}
	if body["previous_response_id"] != nil || body["conversation"] != nil {
		writeError(w, http.StatusBadRequest, "unsupported_state", "MoV Responses shim cannot handle previous_response_id or conversation")
		return
	}
	chatBody, err := responsesToChatBody(body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "responses_shim_error", err.Error())
		return
	}
	chatBody["model"] = body["model"]
	chatRes, err := s.executeMoVChat(r.Context(), r, chatBody, decision)
	if writeRequestDeadline(w, r) {
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "mov_error", err.Error())
		return
	}
	if chatRes.Err != nil && chatRes.Status == 0 {
		writeError(w, http.StatusBadGateway, "upstream_error", chatRes.Err.Error())
		return
	}
	if chatRes.Status < 200 || chatRes.Status >= 300 {
		s.writeUpstreamResult(w, decision, chatRes)
		return
	}
	wrapped, err := chatCompletionToResponse(chatRes.Body, body, chatRes.Target.Model, decision.RouteName, chatRes.TargetName)
	if err != nil {
		writeError(w, http.StatusBadGateway, "responses_wrap_error", err.Error())
		return
	}
	if chatRes.judgeDegradation != "" {
		wrapped = attachXRouterMetadata(wrapped, map[string]any{"degrade_reason": chatRes.judgeDegradation})
	}
	wrappedResult := UpstreamResult{TargetName: chatRes.TargetName, Target: chatRes.Target, Status: http.StatusOK, Headers: map[string]string{"Content-Type": "application/json"}, Body: wrapped, Duration: chatRes.Duration}
	wrappedResult.Headers["x-xrouter-responses-shim"] = "true"
	s.launchShadowCalls(r, chatBody, decision, APIChat, chatRes)
	wrappedResult = s.runSerialListeners(r.Context(), r, body, decision, APIResponses, wrappedResult)
	s.writeUpstreamResult(w, decision, wrappedResult)
}

func (s *Server) executeMoVChat(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	flow := strings.ToLower(strings.TrimSpace(decision.Route.Flow))
	if flow == "" {
		flow = "parallel_synthesize_v1"
	}
	switch flow {
	case "parallel_synthesize_v1", "moa_parallel_synthesize_v1":
		return s.movParallelSynthesize(ctx, r, body, decision)
	case "parallel_synthesize_v2":
		return s.movParallelSynthesizeV2(ctx, r, body, decision)
	case "parallel_race_max_output_v1", "race_max_output_v1", "max_output_race_v1":
		return s.movParallelRaceMaxOutput(ctx, r, body, decision)
	case "boundary_guard_race_v1", "parallel_boundary_guard_race_v1", "degradation_guard_race_v1":
		return s.movBoundaryGuardRace(ctx, r, body, decision)
	case "effort_ladder_race_v1", "reasoning_effort_ladder_race_v1":
		return s.movEffortLadderRace(ctx, r, body, decision)
	case "serial_boundary_escalate_v1", "boundary_guard_escalate_v1":
		return s.movSerialBoundaryEscalate(ctx, r, body, decision)
	case "parallel_judge_select_v1":
		return s.movParallelJudgeSelect(ctx, r, body, decision)
	case "parallel_judge_select_v2":
		return s.movParallelJudgeSelectV2(ctx, r, body, decision)
	case "best_of_n_self_consistency_v1":
		return s.movBestOfN(ctx, r, body, decision)
	case "best_of_n_v2":
		return s.movBestOfNV2(ctx, r, body, decision)
	case "propose_critique_revise_v1":
		return s.movProposeCritiqueRevise(ctx, r, body, decision)
	case "propose_critique_revise_v2":
		return s.movProposeCritiqueReviseV2(ctx, r, body, decision)
	case "serial_chain_relay_v1":
		return s.movSerialChainRelay(ctx, r, body, decision)
	case "serial_chain_relay_v2":
		return s.movSerialChainRelayV2(ctx, r, body, decision)
	case "map_reduce_specialists_v1":
		return s.movParallelSynthesize(ctx, r, body, decision)
	case "map_reduce_specialists_v2":
		return s.movMapReduceSpecialists(ctx, r, body, decision)
	case "verify_then_escalate_v1":
		return s.movVerifyThenEscalate(ctx, r, body, decision)
	case "verify_then_escalate_v2":
		return s.movVerifyThenEscalateV2(ctx, r, body, decision)
	case "cascade_budget_v1":
		return s.movCascadeBudget(ctx, r, body, decision)
	case "cascade_budget_v2":
		return s.movCascadeBudgetV2(ctx, r, body, decision)
	case "dual_path_tool_acting_v1":
		return s.movDualPathToolActing(ctx, r, body, decision)
	case "dual_path_tool_acting_v2":
		return s.movDualPathToolActingV2(ctx, r, body, decision)
	case "shadow_evaluation_v1":
		return s.movShadowEvaluation(ctx, r, body, decision)
	case "hedged_race_v1":
		return s.movHedgedRace(ctx, r, body, decision)
	case "judge_after_race_v1":
		return s.movJudgeAfterRace(ctx, r, body, decision)
	default:
		return UpstreamResult{}, fmt.Errorf("unsupported mov flow %q", flow)
	}
}

func isSupportedMoVFlow(flow string) bool {
	switch strings.ToLower(strings.TrimSpace(flow)) {
	case "",
		"parallel_synthesize_v2",
		"parallel_synthesize_v1", "moa_parallel_synthesize_v1",
		"parallel_race_max_output_v1", "race_max_output_v1", "max_output_race_v1",
		"boundary_guard_race_v1", "parallel_boundary_guard_race_v1", "degradation_guard_race_v1",
		"effort_ladder_race_v1", "reasoning_effort_ladder_race_v1",
		"serial_boundary_escalate_v1", "boundary_guard_escalate_v1",
		"parallel_judge_select_v1",
		"parallel_judge_select_v2",
		"best_of_n_self_consistency_v1",
		"best_of_n_v2",
		"propose_critique_revise_v1",
		"propose_critique_revise_v2",
		"serial_chain_relay_v1",
		"serial_chain_relay_v2",
		"map_reduce_specialists_v1",
		"map_reduce_specialists_v2",
		"verify_then_escalate_v1",
		"verify_then_escalate_v2",
		"cascade_budget_v1",
		"cascade_budget_v2",
		"dual_path_tool_acting_v1",
		"dual_path_tool_acting_v2",
		"hedged_race_v1",
		"judge_after_race_v1",
		"shadow_evaluation_v1":
		return true
	default:
		return false
	}
}

func (s *Server) movParallelSynthesize(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	route := decision.Route
	if len(route.References) == 0 {
		route.References = route.Candidates
	}
	if route.Aggregator == "" {
		if len(route.Fallbacks) > 0 {
			route.Aggregator = route.Fallbacks[0]
		}
		if route.Aggregator == "" && len(route.Candidates) > 0 {
			route.Aggregator = route.Candidates[0]
		}
	}
	if route.Aggregator == "" || len(route.References) == 0 {
		return UpstreamResult{}, fmt.Errorf("parallel_synthesize requires aggregator and references/candidates")
	}
	moaDecision := decision
	moaDecision.Route = route
	moaDecision.Route.Type = "moa"
	return s.executeMoAChat(ctx, r, body, moaDecision)
}

// movParallelSynthesizeV2 是 parallel_synthesize 的新版契约（F01）：
// 默认要求全部必要 reference 成功；只有显式 quorum>0 才允许不足全员；
// 失败/取消的 reference 不能当作空文本参考参与聚合；reducer 唯一。
func (s *Server) movParallelSynthesizeV2(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	route, err := synthesisRoute(decision.Route)
	if err != nil {
		return UpstreamResult{}, err
	}
	if err := s.checkSynthesisBudget(ctx, route); err != nil {
		return UpstreamResult{}, err
	}
	refs := s.collectReferences(ctx, r, body, route, decision.RouteName+"/synthesize-v2")
	usable, err := synthesisQuorum(route, refs)
	if err != nil {
		return UpstreamResult{}, err
	}
	aggBody := buildAggregatorBody(body, route, usable)
	d := decision
	d.TargetNames = uniqueStrings(append([]string{route.Aggregator}, route.Fallbacks...))
	return s.callWithFallback(ctx, aggBody, d, APIChat, withFlowNode(r, "aggregate", "reducer")), nil
}

func synthesisRoute(route RouteConfig) (RouteConfig, error) {
	if len(route.References) == 0 {
		route.References = route.Candidates
	}
	if route.Aggregator == "" {
		route.Aggregator = firstAvailable("", route.Fallbacks, route.Candidates)
	}
	if route.Aggregator == "" || len(route.References) == 0 {
		return route, fmt.Errorf("parallel_synthesize_v2 requires aggregator and references/candidates")
	}
	if route.Quorum > len(route.References) {
		return route, fmt.Errorf("parallel_synthesize_v2 quorum %d exceeds %d references", route.Quorum, len(route.References))
	}
	return route, nil
}

func synthesisQuorum(route RouteConfig, refs []referenceOutput) ([]referenceOutput, error) {
	quorum := route.Quorum
	if quorum <= 0 {
		quorum = len(refs) // 默认全部必需
	}
	usable := make([]referenceOutput, 0, len(refs))
	for _, ref := range refs {
		if ref.Err == "" && strings.TrimSpace(ref.Text) != "" {
			usable = append(usable, ref)
		}
	}
	if len(usable) < quorum {
		return nil, fmt.Errorf("parallel_synthesize_v2 quorum unmet: %d of %d required references succeeded (%d failed)", len(usable), quorum, len(refs)-len(usable))
	}
	return usable, nil
}

// movProposeCritiqueReviseV2 是 PCR 的新版契约（F05）：结构化多 critic 输出
// issues，确定性合并；必要 critic 调用失败/非法结构视为失败（不当作"没有意见"）；
// Revise 保持唯一最终 writer。
func (s *Server) movProposeCritiqueReviseV2(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	route := decision.Route
	draftTarget := firstAvailable(route.Target, route.Candidates, route.References, []string{route.Aggregator})
	critics := uniqueStrings(append(append([]string{}, route.Candidates...), route.References...))
	if draftTarget == "" || len(critics) == 0 {
		return UpstreamResult{}, fmt.Errorf("propose_critique_revise_v2 requires a draft target and at least one critic")
	}
	draft := s.callTargetWithLease(ctx, draftTarget, APIChat, withSystem(body, "Produce a clear first draft."), withFlowNode(r, "propose", "proposer"), WorkClassEssential)
	s.metrics.RecordResult(ctx, decision.RouteName+"/draft", draftTarget, draft)
	if draft.Err != nil || draft.Status < 200 || draft.Status >= 300 {
		return draft, nil
	}
	draftText := textFromResult(draft)
	// 结构化 critic：每个输出 {"issues":["..."]}；解析失败=该 critic 失败。
	type critiqueOut struct {
		Target string
		Issues []string
		Failed bool
	}
	results := make([]critiqueOut, len(critics))
	var wg sync.WaitGroup
	sem := make(chan struct{}, effectiveParallelism(route.Parallelism, len(critics)))
	for i, critic := range critics {
		i, critic := i, critic
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				results[i] = critiqueOut{Target: critic, Failed: true}
				return
			}
			defer func() { <-sem }()
			cb := withSystem(body, "Critique this draft. Return JSON only: {\"issues\":[\"...\"]}.\n\nDRAFT:\n"+draftText)
			cb["response_format"] = map[string]any{"type": "json_object"}
			res := s.callTargetWithLease(ctx, critic, APIChat, cb, withFlowNode(r, fmt.Sprintf("critic_%d", i), "critic"), WorkClassEnhancement)
			s.metrics.RecordResult(ctx, decision.RouteName+"/critic", critic, res)
			out := critiqueOut{Target: critic}
			if res.Err != nil || res.Status < 200 || res.Status >= 300 {
				out.Failed = true
			} else {
				var obj map[string]any
				if err := json.Unmarshal(res.Body, &obj); err != nil {
					out.Failed = true
				} else {
					var parsed struct {
						Issues []string `json:"issues"`
					}
					if err := json.Unmarshal([]byte(extractChatText(obj)), &parsed); err != nil || parsed.Issues == nil {
						out.Failed = true
					} else {
						out.Issues = parsed.Issues
					}
				}
			}
			results[i] = out
		}()
	}
	wg.Wait()
	// 必要 critic：任一失败即失败，不把调用失败当作"没有意见"。
	merged := []string{}
	for _, out := range results {
		if out.Failed {
			return UpstreamResult{}, fmt.Errorf("propose_critique_revise_v2 required critic %q failed", out.Target)
		}
		merged = append(merged, out.Issues...)
	}
	// 确定性合并：按字典序去重。
	sort.Strings(merged)
	deduped := merged[:0]
	for i, issue := range merged {
		if i == 0 || issue != merged[i-1] {
			deduped = append(deduped, issue)
		}
	}
	var issueBlock strings.Builder
	for _, issue := range deduped {
		issueBlock.WriteString("- ")
		issueBlock.WriteString(issue)
		issueBlock.WriteString("\n")
	}
	reviser := firstNonEmpty(route.Aggregator, draftTarget)
	finalBody := withSystem(body, "Revise the answer addressing every critique. Return only the final answer.\n\nDRAFT:\n"+draftText+"\n\nCRITIQUES:\n"+issueBlock.String())
	d := decision
	d.TargetNames = []string{reviser}
	return s.callWithFallback(ctx, finalBody, d, APIChat, withFlowNode(r, "revise", "reviser")), nil
}

// movSerialChainRelayV2 是串行链的新版契约（F06）：独立 stage ID，不对 Target
// 去重（同一 Target 可在多个 stage 重复调用并分别记账）；每步输入来源清晰；
// 默认失败即停。
func (s *Server) movSerialChainRelayV2(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	chain := append(append([]string{}, decision.Route.Candidates...), decision.Route.References...)
	if decision.Route.Target != "" {
		chain = append([]string{decision.Route.Target}, chain...)
	}
	if decision.Route.Aggregator != "" {
		chain = append(chain, decision.Route.Aggregator)
	}
	// stage ID 唯一且保留重复 Target：stage_i 标识步骤，不去重 chain。
	if len(chain) == 0 {
		return UpstreamResult{}, fmt.Errorf("serial_chain_relay_v2 requires targets")
	}
	currentBody := cloneJSONMap(body)
	var last UpstreamResult
	for i, target := range chain {
		stageID := fmt.Sprintf("%s/stage_%d", decision.RouteName, i)
		if i > 0 {
			if last.Err != nil || last.Status < 200 || last.Status >= 300 {
				return last, nil
			}
			currentBody = withSystem(body, fmt.Sprintf("Continue from the previous stage output. Improve it and return the best current answer.\n\nPREVIOUS OUTPUT:\n%s", textFromResult(last)))
		}
		last = s.callTargetWithLease(ctx, target, APIChat, currentBody, withFlowNode(r, fmt.Sprintf("stage_%d", i), "stage"), WorkClassEssential)
		s.metrics.RecordResult(ctx, stageID, target, last)
	}
	return last, nil
}

// movVerifyThenEscalateV2 是验证升级的新版契约（F07）：verifier 严格
// pass/fail/abstain 三态；fail 或 abstain 默认升级；verifier 调用失败/非法
// 输出不标记 pass；预算不足时明确失败而不是谎称验证通过。
func (s *Server) movVerifyThenEscalateV2(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	route := decision.Route
	primary := firstAvailable(route.Target, route.Candidates, route.References)
	if primary == "" {
		return UpstreamResult{}, fmt.Errorf("verify_then_escalate_v2 requires primary target")
	}
	primaryRes := s.callTargetWithLease(ctx, primary, APIChat, body, withFlowNode(r, "primary", "primary"), WorkClassEssential)
	s.metrics.RecordResult(ctx, decision.RouteName+"/primary", primary, primaryRes)
	if primaryRes.Err != nil || primaryRes.Status < 200 || primaryRes.Status >= 300 {
		return primaryRes, nil
	}
	// verifier 角色：显式 judge.target，否则第一个非 primary 候选（不是第 1 个索引）。
	verifier := route.Judge.Target
	if verifier == "" {
		for _, candidate := range uniqueStrings(append(append([]string{}, route.Candidates...), route.References...)) {
			if candidate != primary {
				verifier = candidate
				break
			}
		}
	}
	if verifier == "" {
		return UpstreamResult{}, fmt.Errorf("verify_then_escalate_v2 requires a verifier (judge.target or second candidate)")
	}
	primaryText := textFromResult(primaryRes)
	verifyBody := withSystem(body, "Verify the following answer. Return JSON only: {\"verdict\":\"pass\"|\"fail\"|\"abstain\",\"reason\":\"...\"}.\n\nANSWER:\n"+primaryText)
	verifyBody["response_format"] = map[string]any{"type": "json_object"}
	verifyBody["temperature"] = 0
	verifyRes := s.callTargetWithLease(ctx, verifier, APIChat, verifyBody, withFlowNode(r, "verify", "verifier"), WorkClassEnhancement)
	s.metrics.RecordResult(ctx, decision.RouteName+"/verifier", verifier, verifyRes)
	verdict := "abstain"
	if verifyRes.Err == nil && verifyRes.Status >= 200 && verifyRes.Status < 300 {
		var obj map[string]any
		if err := json.Unmarshal(verifyRes.Body, &obj); err == nil {
			var parsed struct {
				Verdict string `json:"verdict"`
			}
			if err := json.Unmarshal([]byte(extractChatText(obj)), &parsed); err == nil {
				switch strings.ToLower(strings.TrimSpace(parsed.Verdict)) {
				case "pass", "fail", "abstain":
					verdict = strings.ToLower(strings.TrimSpace(parsed.Verdict))
				}
			}
		}
	}
	if verdict == "pass" {
		return primaryRes, nil
	}
	// fail/abstain/verifier 失败都升级；升级目标不能与 primary/verifier 相同。
	escalation := route.Aggregator
	if escalation == "" {
		for _, candidate := range uniqueStrings(append(append([]string{}, route.Candidates...), route.References...)) {
			if candidate != primary && candidate != verifier {
				escalation = candidate
				break
			}
		}
	}
	if escalation == "" {
		// 无法升级就明确失败：fail/abstain 都不允许把未经验证的原答案当 200 返回。
		return UpstreamResult{}, fmt.Errorf("verify_then_escalate_v2 verdict %q requires escalation but no escalation target is configured", verdict)
	}
	finalBody := withSystem(body, fmt.Sprintf("The initial answer received verdict %q. Produce a stronger final answer.\n\nINITIAL ANSWER:\n%s\n\nVERIFIER:\n%s", verdict, primaryText, textFromResult(verifyRes)))
	d := decision
	d.TargetNames = []string{escalation}
	return s.callWithFallback(ctx, finalBody, d, APIChat, withFlowNode(r, "escalate", "escalation")), nil
}

// movCascadeBudgetV2 是级联的新版契约（F08）：默认 fresh retry（前一阶段答案
// 不注入后一阶段输入）；每个阶段用 cascadeResultAcceptable 判断接受；累计预算
// 不重置；全部阶段未接受时失败（不默认返回带标记的退化 200）。
func (s *Server) movCascadeBudgetV2(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	route := decision.Route
	chain := append(append([]string{}, route.Candidates...), route.Fallbacks...)
	if route.Target != "" {
		chain = append([]string{route.Target}, chain...)
	}
	chain = uniqueStrings(chain)
	if len(chain) == 0 {
		return UpstreamResult{}, fmt.Errorf("cascade_budget_v2 requires target/candidates")
	}
	freshBody := cloneJSONMap(body)
	freshBody["stream"] = false
	var last UpstreamResult
	for i, target := range chain {
		// fresh retry：每个阶段拿到原始请求，不带前序错误答案。
		res := s.callTargetWithLease(ctx, target, APIChat, freshBody, withFlowNode(r, fmt.Sprintf("stage_%d", i), "stage"), WorkClassEssential)
		s.metrics.RecordResult(ctx, decision.RouteName+"/cascade", target, res)
		last = res
		if cascadeResultAcceptable(res, freshBody, route.Race) {
			return res, nil
		}
	}
	return UpstreamResult{}, fmt.Errorf("cascade_budget_v2 exhausted all %d stages without an acceptable result (last status %d)", len(chain), last.Status)
}

// movBestOfNV2 是自适应 Best-of-N 的新版契约（F04）：首批 sample_min（默认 3），
// 无严格多数再补 2 个；每个采样独立 attempt，不重复采旧样本；
// 按精确十进制数、JSON 结构或空白归一的文本判定多数。
func (s *Server) movBestOfNV2(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	route := decision.Route
	target := firstNonEmpty(route.Target, route.Aggregator)
	if target == "" && len(route.Candidates) > 0 {
		target = route.Candidates[0]
	}
	if target == "" {
		return UpstreamResult{}, fmt.Errorf("best_of_n_v2 requires target/candidate")
	}
	nMin, nMax := route.SampleMin, route.SampleMax
	if nMin <= 0 {
		nMin = 3
	}
	if nMax <= 0 {
		nMax = 5
	}
	if nMin < 1 || nMax < nMin || nMax > 16 {
		return UpstreamResult{}, fmt.Errorf("best_of_n_v2 requires 1 <= sample_min <= sample_max <= 16")
	}
	// 先应用现有采样默认值的优先级。只在派生样本中调整多样性，汇总仍用原请求。
	sampleBase := cloneTopLevelJSONMap(body)
	if t, ok := s.targetByName(target); ok {
		for _, key := range []string{"temperature", "top_p"} {
			if _, set := sampleBase[key]; !set && t.ExtraBody[key] != nil {
				sampleBase[key] = t.ExtraBody[key]
			}
		}
	}
	sample := func(offset, batch int) []referenceOutput {
		out := make([]referenceOutput, batch)
		var wg sync.WaitGroup
		sem := make(chan struct{}, effectiveParallelism(route.Parallelism, batch))
		for i := 0; i < batch; i++ {
			i := i
			wg.Add(1)
			go func() {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
				case <-ctx.Done():
					out[i] = referenceOutput{Target: target, Err: "request canceled"}
					return
				}
				defer func() { <-sem }()
				sampleBody := buildReferenceBody(sampleBase, route, offset+i)
				applySamplingDiversity(sampleBody, offset+i)
				req := withFlowNode(r, fmt.Sprintf("sample_%d", offset+i), "sample")
				res := s.callTargetWithLease(ctx, target, APIChat, sampleBody, req, WorkClassEssential)
				s.metrics.RecordResult(ctx, decision.RouteName+"/sample", target, res)
				ref := referenceOutput{Target: target}
				if t, ok := s.targetByName(target); ok {
					ref.Model = t.Model
				}
				if res.Err != nil {
					ref.Err = "sample failed"
				} else if res.Status < 200 || res.Status >= 300 {
					ref.Err = fmt.Sprintf("sample status %d", res.Status)
				} else {
					var obj map[string]any
					if err := json.Unmarshal(res.Body, &obj); err != nil {
						ref.Err = err.Error()
					} else {
						ref.Text = extractChatText(obj)
						if strings.TrimSpace(ref.Text) == "" {
							ref.Err = "sample returned no text"
						} else {
							ref.Result = &res
						}
					}
				}
				out[i] = ref
			}()
		}
		wg.Wait()
		return out
	}
	tally := func(samples []referenceOutput) (key string, count, usable int) {
		counts := map[string]int{}
		for _, ref := range samples {
			if ref.Err != "" || strings.TrimSpace(ref.Text) == "" {
				continue
			}
			usable++
			counts[consistencyKey(ref.Text)]++
		}
		best := ""
		bestCount := 0
		for k, c := range counts {
			if c > bestCount || (c == bestCount && k < best) {
				best, bestCount = k, c
			}
		}
		return best, bestCount, usable
	}
	all := sample(0, nMin)
	key, count, usable := tally(all)
	for count*2 <= usable && len(all) < nMax {
		add := nMax - len(all)
		if add > 2 {
			add = 2
		}
		all = append(all, sample(len(all), add)...)
		key, count, usable = tally(all)
	}
	if usable == 0 {
		return UpstreamResult{}, fmt.Errorf("all best_of_n_v2 samples failed")
	}
	if count*2 > usable {
		// 严格多数：返回一个原始完成（保留真实 usage/finish_reason）。
		for _, ref := range all {
			if ref.Err == "" && consistencyKey(ref.Text) == key && ref.Result != nil {
				return *ref.Result, nil
			}
		}
	}
	// 无多数：显式聚合，不把首个样本冒充共识。
	agg := route.Aggregator
	if agg == "" {
		agg = target
	}
	aggRoute := route
	aggRoute.Aggregator = agg
	aggBody := buildAggregatorBody(body, aggRoute, all)
	d := decision
	d.TargetNames = uniqueStrings(append([]string{agg}, route.Fallbacks...))
	return s.callWithFallback(ctx, aggBody, d, APIChat, withFlowNode(r, "majority_escalation", "reducer")), nil
}

// hedge_threshold_ms 是备用的最早启动时间。主尝试提前结束也不能跳过阈值，
// 达到阈值后还要等到有空闲并行槽位才派发下一项。
func (s *Server) movHedgedRace(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	route := decision.Route
	targets := uniqueStrings(route.Race.Targets)
	if len(targets) == 0 {
		targets = uniqueStrings(append(append([]string{}, route.Candidates...), route.Target))
	}
	if len(targets) == 0 {
		return UpstreamResult{}, fmt.Errorf("hedged_race_v1 requires targets/candidates")
	}
	limit, parallel := s.scheduler.raceLimits(scheduleID(ctx), len(targets), route.Parallelism)
	if limit == 0 {
		return UpstreamResult{}, ErrRequestBudget
	}
	raceCtx, cancel := context.WithCancel(ctx)
	results := make(chan raceAttempt, parallel)
	next, active, allowed := 0, 0, 1
	defer func() {
		cancel()
		// 返回前收齐已启动尝试的终态，避免取消后仍有租约或日志悬挂。
		for active > 0 {
			<-results
			active--
		}
	}()
	var hedge <-chan time.Time
	if limit > 1 {
		timer := time.NewTimer(hedgeDelay(route))
		defer timer.Stop()
		hedge = timer.C
	}
	for {
		for next < allowed && active < parallel && ctx.Err() == nil {
			index := next
			next++
			active++
			go func() {
				p := racePlan{Target: targets[index], Replica: 1}
				results <- s.runOneRaceAttempt(raceCtx, r, body, route, decision.RouteName+"/hedged", index, p)
			}()
		}
		if err := ctx.Err(); err != nil {
			return UpstreamResult{}, err
		}
		if active == 0 && hedge == nil {
			return UpstreamResult{}, fmt.Errorf("hedged_race_v1 produced no acceptable result")
		}
		select {
		case att := <-results:
			active--
			if att.Succeeded && !raceLooksDegraded(att.Metrics, route.Race) {
				att.Result.Body = addRaceMetadata(att.Result.Body, decision.RouteName, att, []raceAttempt{att}, route.Race)
				return att.Result, nil
			}
			if att.Result.Status >= 300 && !retryableStatus(att.Result.Status) {
				allowed, hedge = next, nil
				if active == 0 {
					return att.Result, nil
				}
			}
		case <-hedge:
			allowed, hedge = limit, nil
		case <-ctx.Done():
			return UpstreamResult{}, ctx.Err()
		}
	}
}

// movJudgeAfterRace 在 race 完成后用 Judge 对成功候选做一次 probe 裁决（F10）：
// Judge 计 enhancement 租约与总调用预算，裁决失败或置信度不足时回退 Race 原排名。
func (s *Server) movJudgeAfterRace(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	route := decision.Route
	if strings.TrimSpace(route.Race.Selection) == "" {
		route.Race.Selection = "max_output"
	}
	attempts := s.runRaceAttempts(ctx, r, body, route, decision.RouteName+"/judge-after")
	res, err := selectRaceResult(attempts, route, decision.RouteName)
	if err != nil {
		return res, err
	}
	// 收集成功候选（≤3）交给 Judge 匿名复评。
	var successes []raceAttempt
	for _, a := range attempts {
		if a.Succeeded && !raceLooksDegraded(a.Metrics, route.Race) {
			successes = append(successes, a)
		}
	}
	judgeTarget := firstNonEmpty(route.Judge.Target, route.Aggregator)
	if len(successes) < 2 || judgeTarget == "" {
		return res, nil // 单一成功候选没有可比项；Judge 不是必须
	}
	letters := []string{"A", "B", "C"}
	var b strings.Builder
	b.WriteString("Two or more answers were produced for the same request. Return JSON only: {\"pick\":\"A\"|\"B\"|\"C\",\"confidence\":0.0}.\n")
	if original := strings.TrimSpace(requestText(body, APIChat)); original != "" {
		b.WriteString("\nOriginal request:\n" + truncateRunes(original, 1500) + "\n")
	}
	for i, att := range successes {
		if i >= len(letters) {
			break
		}
		b.WriteString(fmt.Sprintf("\nAnswer %s:\n%s\n", letters[i], textFromResult(att.Result)))
	}
	judgeBody := map[string]any{"model": judgeTarget, "stream": false, "temperature": 0, "response_format": map[string]any{"type": "json_object"}, "messages": []any{map[string]any{"role": "user", "content": b.String()}}}
	inheritProviderAPIKeys(judgeBody, body)
	judgeRes := s.callTargetWithLease(ctx, judgeTarget, APIChat, judgeBody, withFlowNode(r, "judge", "judge"), WorkClassEnhancement)
	s.metrics.RecordResult(ctx, decision.RouteName+"/judge-after", judgeTarget, judgeRes)
	index, reason := judgeSelection(judgeRes, letters[:min(len(letters), len(successes))])
	if reason != "" {
		return s.judgeFallback(r, res, reason), nil
	}
	winner := successes[index]
	winner.Result.Body = addRaceMetadata(winner.Result.Body, decision.RouteName, winner, attempts, route.Race)
	return winner.Result, nil
}

// movDualPathToolActingV2 是双路径工具执行的新版契约（F11）：Actor 是唯一
// 工具所有者并完整透传工具调用；Observer 只做 posthoc 评估（无 tools 字段，
// 由 shadow 机制剥离）；后台失败不改变主回答，且独立计入 background 预算。
func (s *Server) movDualPathToolActingV2(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	actor := firstAvailable(decision.Route.Target, decision.Route.Candidates, []string{decision.Route.Aggregator})
	if actor == "" {
		return UpstreamResult{}, fmt.Errorf("dual_path_tool_acting_v2 requires an actor target")
	}
	d := decision
	d.TargetNames = []string{actor}
	// 工具调用只属于 Actor：主路径保留 tools 原样透传。
	return s.callWithFallback(ctx, body, d, APIChat, r), nil
}

// movParallelJudgeSelectV2 是 judge select 的新版契约（F03）：成功候选匿名
// 稳定编号后交给 Judge；低置信/解析失败/超时按预先固定的基础排名（候选顺序）
// 选择成功项并记录降级原因，不由完成时序随机挑选。
func (s *Server) movParallelJudgeSelectV2(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	route := decision.Route
	candidates := uniqueStrings(append(append([]string{}, route.Candidates...), route.References...))
	if len(candidates) < 2 {
		return UpstreamResult{}, fmt.Errorf("parallel_judge_select_v2 requires at least two candidates")
	}
	route.References = candidates
	refs := s.collectReferences(ctx, r, body, route, decision.RouteName+"/judge-select-v2")
	// 固定基础排名：候选配置顺序中第一个成功者；不依赖完成时序。
	successes := make([]referenceOutput, 0, len(refs))
	for _, ref := range refs {
		if ref.Err == "" && ref.Result != nil && strings.TrimSpace(ref.Text) != "" {
			successes = append(successes, ref)
		}
	}
	if len(successes) == 0 {
		return UpstreamResult{}, fmt.Errorf("all judge-select candidates failed")
	}
	judgeTarget := firstNonEmpty(route.Judge.Target, route.Aggregator)
	if judgeTarget == "" {
		// 无 Judge：按固定基础排名选择，记录原因。
		return s.judgeFallback(r, *successes[0].Result, "judge_degraded:no_target"), nil
	}
	// 匿名稳定编号：Judge 只看到 Candidate A/B/C...，看不到 target 身份。
	letters := []string{"A", "B", "C", "D", "E", "F", "G", "H"}
	var b strings.Builder
	b.WriteString("Select the best candidate. Return JSON only: {\"pick\":\"A\",\"confidence\":0.0,\"reason\":\"...\"}.\n")
	if original := strings.TrimSpace(requestText(body, APIChat)); original != "" {
		b.WriteString("\nOriginal user request:\n")
		b.WriteString(truncateRunes(original, 2000))
		b.WriteString("\n")
	}
	for i, ref := range successes {
		if i >= len(letters) {
			break
		}
		b.WriteString(fmt.Sprintf("\nCandidate %s:\n%s\n", letters[i], ref.Text))
	}
	judgeBody := map[string]any{"model": judgeTarget, "stream": false, "temperature": 0, "response_format": map[string]any{"type": "json_object"}, "messages": []any{map[string]any{"role": "user", "content": b.String()}}}
	inheritProviderAPIKeys(judgeBody, body)
	judgeRes := s.callTargetWithLease(ctx, judgeTarget, APIChat, judgeBody, withFlowNode(r, "judge", "judge"), WorkClassEnhancement)
	s.metrics.RecordResult(ctx, decision.RouteName+"/judge", judgeTarget, judgeRes)
	index, reason := judgeSelection(judgeRes, letters[:min(len(letters), len(successes))])
	if reason != "" {
		return s.judgeFallback(r, *successes[0].Result, reason), nil
	}
	return *successes[index].Result, nil
}

// 只在实际展示给 Judge 的成功候选中选取。整体解码失败时不从说明文字猜答案。
func judgeSelection(judge UpstreamResult, letters []string) (int, string) {
	if judge.Err != nil || judge.Status < 200 || judge.Status >= 300 {
		return -1, "judge_degraded:call_failed"
	}
	var obj map[string]any
	var parsed struct {
		Pick       string   `json:"pick"`
		Confidence *float64 `json:"confidence"`
	}
	if json.Unmarshal(judge.Body, &obj) != nil || json.Unmarshal([]byte(extractChatText(obj)), &parsed) != nil ||
		parsed.Pick == "" || parsed.Confidence == nil || *parsed.Confidence < 0 || *parsed.Confidence > 1 {
		return -1, "judge_degraded:invalid_response"
	}
	if *parsed.Confidence < 0.5 {
		return -1, "judge_degraded:low_confidence"
	}
	for i, letter := range letters {
		if letter == parsed.Pick {
			return i, ""
		}
	}
	return -1, "judge_degraded:unknown_pick"
}

func (s *Server) judgeFallback(r *http.Request, selected UpstreamResult, reason string) UpstreamResult {
	selected.judgeDegradation = reason
	selected.Body = attachXRouterMetadata(selected.Body, map[string]any{"degrade_reason": reason})
	event := NewEvaluationEvent(requestIDFromContext(r), "judge_select", selected.TargetName)
	event.PlanID, event.Reason = requestTrace(r).planID, reason
	event.Metadata = map[string]any{"result_id": selected.attemptID}
	s.emitEvent(event)
	return selected
}

// movMapReduceSpecialists 是真正的 Map-Reduce（F02）：拆分器把请求拆成
// 结构化子任务（每个 Map 收到不同的实际输入），specialist 并行处理子任务，
// 唯一 Reducer 汇总。拆分非法/重复/越界/超深直接失败，不静默退化成同题多答。
func (s *Server) movMapReduceSpecialists(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	route := decision.Route
	maxSubtasks := route.MaxSubtasks
	if maxSubtasks <= 0 {
		maxSubtasks = 4
	}
	if maxSubtasks > 8 {
		return UpstreamResult{}, fmt.Errorf("map_reduce_specialists_v2 max_subtasks %d exceeds the supported bound 8", maxSubtasks)
	}
	if len(route.References) < 2 {
		return UpstreamResult{}, fmt.Errorf("map_reduce_specialists_v2 requires a splitter target and at least one specialist (references)")
	}
	splitter, specialists := route.References[0], route.References[1:]
	// 1) 拆分器调用本身计预算。
	splitBody := withSystem(body, fmt.Sprintf(
		"Decompose the user request into 2 to %d independent subtasks. Return JSON only: {\"subtasks\":[{\"id\":\"s1\",\"task\":\"...\"}]}. Subtasks must be distinct and each self-contained.",
		maxSubtasks))
	splitBody["response_format"] = map[string]any{"type": "json_object"}
	splitBody["temperature"] = 0
	splitRes := s.callTargetWithLease(ctx, splitter, APIChat, splitBody, withFlowNode(r, "split", "splitter"), WorkClassEssential)
	s.metrics.RecordResult(ctx, decision.RouteName+"/split", splitter, splitRes)
	if splitRes.Err != nil || splitRes.Status < 200 || splitRes.Status >= 300 {
		return splitRes, nil
	}
	// 严格解析拆分结果。
	type subtask struct {
		ID   string `json:"id"`
		Task string `json:"task"`
	}
	var split struct {
		Subtasks []subtask `json:"subtasks"`
	}
	var splitObj map[string]any
	if err := json.Unmarshal(splitRes.Body, &splitObj); err != nil {
		return UpstreamResult{}, fmt.Errorf("map_reduce splitter returned invalid JSON")
	}
	if err := json.Unmarshal([]byte(extractChatText(splitObj)), &split); err != nil || len(split.Subtasks) == 0 {
		return UpstreamResult{}, fmt.Errorf("map_reduce splitter returned no parseable subtasks")
	}
	if len(split.Subtasks) < 2 || len(split.Subtasks) > maxSubtasks {
		return UpstreamResult{}, fmt.Errorf("map_reduce splitter produced %d subtasks, allowed 2..%d", len(split.Subtasks), maxSubtasks)
	}
	seenTasks := map[string]bool{}
	for _, st := range split.Subtasks {
		if strings.TrimSpace(st.Task) == "" {
			return UpstreamResult{}, fmt.Errorf("map_reduce subtask %q has an empty task", st.ID)
		}
		key := answerKey(st.Task, false)
		if seenTasks[key] {
			return UpstreamResult{}, fmt.Errorf("map_reduce subtask %q duplicates another subtask", st.ID)
		}
		seenTasks[key] = true
	}
	// 2) 每个 Map 收到不同的实际子任务输入；必要子任务失败整体失败。
	type mapOutput struct {
		ID   string
		Text string
	}
	outputs := make([]mapOutput, len(split.Subtasks))
	parallelism := effectiveParallelism(route.Parallelism, len(split.Subtasks))
	sem := make(chan struct{}, parallelism)
	var wg sync.WaitGroup
	var mu sync.Mutex
	firstFailure := ""
	for i, st := range split.Subtasks {
		i, st := i, st
		specialist := specialists[i%len(specialists)]
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				mu.Lock()
				if firstFailure == "" {
					firstFailure = "request canceled"
				}
				mu.Unlock()
				return
			}
			defer func() { <-sem }()
			mapBody := withSystem(cloneJSONMap(body), fmt.Sprintf("Complete this subtask as part of a larger request. Subtask %s:\n%s", st.ID, st.Task))
			res := s.callTargetWithLease(ctx, specialist, APIChat, mapBody, withFlowNode(r, fmt.Sprintf("map_%d", i), "specialist"), WorkClassEssential)
			s.metrics.RecordResult(ctx, decision.RouteName+"/map", specialist, res)
			text := ""
			if res.Err == nil && res.Status >= 200 && res.Status < 300 {
				text = textFromResult(res)
			}
			mu.Lock()
			defer mu.Unlock()
			if strings.TrimSpace(text) == "" {
				if firstFailure == "" {
					firstFailure = fmt.Sprintf("map subtask %s failed", st.ID)
				}
				return
			}
			outputs[i] = mapOutput{ID: st.ID, Text: text}
		}()
	}
	wg.Wait()
	if firstFailure != "" {
		return UpstreamResult{}, fmt.Errorf("map_reduce failed: %s", firstFailure)
	}
	// 3) 唯一 Reducer：全部子任务输出按 ID 稳定排序后汇总。
	sort.Slice(outputs, func(i, j int) bool { return outputs[i].ID < outputs[j].ID })
	var b strings.Builder
	for _, out := range outputs {
		b.WriteString(fmt.Sprintf("\n<subtask id=\"%s\">\n%s\n</subtask>\n", out.ID, out.Text))
	}
	reducer := route.Aggregator
	if reducer == "" {
		reducer = splitter
	}
	reduceBody := withSystem(body, "Combine the completed subtask outputs into one coherent final answer.\n"+b.String())
	d := decision
	d.TargetNames = uniqueStrings(append([]string{reducer}, route.Fallbacks...))
	return s.callWithFallback(ctx, reduceBody, d, APIChat, withFlowNode(r, "reduce", "reducer")), nil
}

func (s *Server) movParallelJudgeSelect(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	route := decision.Route
	candidates := uniqueStrings(append(append([]string{}, route.Candidates...), route.References...))
	if len(candidates) == 0 {
		return UpstreamResult{}, fmt.Errorf("parallel_judge_select requires candidates or references")
	}
	route.References = candidates
	refs := s.collectReferences(ctx, r, body, route, decision.RouteName+"/judge-select")
	selected := firstUsableReference(refs)
	if route.Judge.Target != "" || route.Aggregator != "" {
		judgeTarget := firstNonEmpty(route.Judge.Target, route.Aggregator)
		if pick := s.askJudgeToSelect(ctx, r, body, judgeTarget, refs, decision.RouteName); pick != "" {
			for _, ref := range refs {
				if ref.Target == pick && ref.Err == "" {
					selected = ref
					break
				}
			}
		}
	}
	if selected.Target == "" {
		return UpstreamResult{}, fmt.Errorf("all candidate calls failed")
	}
	if selected.Result != nil {
		return *selected.Result, nil
	}
	return syntheticChatResult(selected.Target, selected.Model, selected.Text, decision.RouteName), nil
}

func (s *Server) movBestOfN(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	route := decision.Route
	if len(route.References) == 0 {
		target := firstNonEmpty(route.Target, route.Aggregator)
		if target == "" && len(route.Candidates) > 0 {
			target = route.Candidates[0]
		}
		if target == "" {
			return UpstreamResult{}, fmt.Errorf("best_of_n requires target/candidate")
		}
		n := route.Parallelism
		if n <= 0 {
			n = 3
		}
		for i := 0; i < n; i++ {
			route.References = append(route.References, target)
		}
	}
	refs := s.collectReferences(ctx, r, body, route, decision.RouteName+"/self-consistency")
	counts := map[string]int{}
	best := -1
	bestCount := 0
	usable := 0
	for i, ref := range refs {
		if ref.Err != "" || strings.TrimSpace(ref.Text) == "" {
			continue
		}
		usable++
		key := answerKey(ref.Text, false)
		counts[key]++
		if counts[key] > bestCount {
			best = i
			bestCount = counts[key]
		}
	}
	if usable == 0 {
		return UpstreamResult{}, fmt.Errorf("all self-consistency samples failed")
	}
	if usable < len(refs) && !route.AllowPartial {
		return UpstreamResult{}, fmt.Errorf("self-consistency samples failed and allow_partial=false")
	}
	if bestCount*2 > usable {
		// Return one original completion, preserving its actual usage and finish_reason.
		return *refs[best].Result, nil
	}
	// No strict majority: explicitly escalate/synthesize, never label the first
	// sample as a consensus. The fallback target is deterministic when omitted.
	if route.Aggregator == "" {
		route.Aggregator = route.References[0]
	}
	agg := buildAggregatorBody(body, route, refs)
	d := decision
	d.TargetNames = uniqueStrings(append([]string{route.Aggregator}, route.Fallbacks...))
	return s.callWithFallback(ctx, agg, d, APIChat, withFlowNode(r, "disagreement_escalation", "reducer")), nil

}

func (s *Server) movProposeCritiqueRevise(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	route := decision.Route
	draftTarget := firstAvailable(route.Target, route.Candidates, route.References, []string{route.Aggregator})
	criticTarget := nthAvailable(1, route.Candidates, route.References)
	reviserTarget := firstNonEmpty(route.Aggregator, nthAvailable(2, route.Candidates, route.References), draftTarget)
	if draftTarget == "" || criticTarget == "" || reviserTarget == "" {
		return UpstreamResult{}, fmt.Errorf("propose_critique_revise requires draft, critic, reviser targets")
	}
	draft := s.callTargetWithLease(ctx, draftTarget, APIChat, withSystem(body, "Produce a clear first draft."), withFlowNode(r, "propose", "proposer"), WorkClassEssential)
	s.metrics.RecordResult(ctx, decision.RouteName+"/draft", draftTarget, draft)
	if draft.Err != nil || draft.Status < 200 || draft.Status >= 300 {
		return draft, nil
	}
	draftText := textFromResult(draft)
	critiqueBody := withSystem(body, "Critique this draft for correctness, omissions, and ambiguity.\n\nDRAFT:\n"+draftText)
	critique := s.callTargetWithLease(ctx, criticTarget, APIChat, critiqueBody, withFlowNode(r, "critique", "critic"), WorkClassEnhancement)
	s.metrics.RecordResult(ctx, decision.RouteName+"/critic", criticTarget, critique)
	critiqueText := textFromResult(critique)
	finalBody := withSystem(body, "Revise the answer using the draft and critique. Return only the final answer.\n\nDRAFT:\n"+draftText+"\n\nCRITIQUE:\n"+critiqueText)
	finalDecision := decision
	finalDecision.TargetNames = []string{reviserTarget}
	return s.callWithFallback(ctx, finalBody, finalDecision, APIChat, withFlowNode(r, "revise", "reviser")), nil
}

func (s *Server) movSerialChainRelay(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	chain := append(append([]string{}, decision.Route.Candidates...), decision.Route.References...)
	if decision.Route.Target != "" {
		chain = append([]string{decision.Route.Target}, chain...)
	}
	if decision.Route.Aggregator != "" {
		chain = append(chain, decision.Route.Aggregator)
	}
	chain = uniqueStrings(chain)
	if len(chain) == 0 {
		return UpstreamResult{}, fmt.Errorf("serial_chain_relay requires targets")
	}
	currentBody := cloneJSONMap(body)
	var last UpstreamResult
	for i, target := range chain {
		if i > 0 {
			currentBody = withSystem(body, fmt.Sprintf("Continue from the previous model output. Improve it and return the best current answer.\n\nPREVIOUS OUTPUT:\n%s", textFromResult(last)))
		}
		last = s.callTargetWithLease(ctx, target, APIChat, currentBody, withFlowNode(r, fmt.Sprintf("stage_%d", i), "stage"), WorkClassEssential)
		s.metrics.RecordResult(ctx, decision.RouteName+"/serial", target, last)
		if last.Err != nil || last.Status < 200 || last.Status >= 300 {
			return last, nil
		}
	}
	return last, nil
}

func (s *Server) movVerifyThenEscalate(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	route := decision.Route
	primary := firstAvailable(route.Target, route.Candidates, route.References)
	if primary == "" {
		return UpstreamResult{}, fmt.Errorf("verify_then_escalate requires primary target")
	}
	primaryRes := s.callTargetWithLease(ctx, primary, APIChat, body, withFlowNode(r, "primary", "primary"), WorkClassEssential)
	s.metrics.RecordResult(ctx, decision.RouteName+"/verify-primary", primary, primaryRes)
	if primaryRes.Err != nil || primaryRes.Status < 200 || primaryRes.Status >= 300 {
		return primaryRes, nil
	}
	verifier := firstNonEmpty(route.Judge.Target, nthAvailable(1, route.Candidates, route.References))
	if verifier == "" {
		return primaryRes, nil
	}
	primaryText := textFromResult(primaryRes)
	verifyBody := withSystem(body, "Verify the following answer. Return JSON only: {\"pass\":true|false,\"reason\":\"...\"}.\n\nANSWER:\n"+primaryText)
	verifyBody["response_format"] = map[string]any{"type": "json_object"}
	verifyBody["temperature"] = 0
	verifyRes := s.callTargetWithLease(ctx, verifier, APIChat, verifyBody, withFlowNode(r, "verify", "verifier"), WorkClassEnhancement)
	s.metrics.RecordResult(ctx, decision.RouteName+"/verifier", verifier, verifyRes)
	verifyText := textFromResult(verifyRes)
	if verifyRes.Err == nil && verifyRes.Status >= 200 && verifyRes.Status < 300 && verificationPassed(verifyText) {
		return primaryRes, nil
	}
	escalation := firstNonEmpty(route.Aggregator, nthAvailable(2, route.Candidates, route.References), primary)
	finalBody := withSystem(body, "The initial answer did not pass verification or verification failed. Produce a stronger final answer.\n\nINITIAL ANSWER:\n"+primaryText+"\n\nVERIFIER:\n"+verifyText)
	finalDecision := decision
	finalDecision.TargetNames = []string{escalation}
	return s.callWithFallback(ctx, finalBody, finalDecision, APIChat, withFlowNode(r, "escalate", "escalation")), nil
}

func (s *Server) movCascadeBudget(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	chain := append(append([]string{}, decision.Route.Candidates...), decision.Route.Fallbacks...)
	if decision.Route.Target != "" {
		chain = append([]string{decision.Route.Target}, chain...)
	}
	// The explicit primary may also appear in candidates/fallbacks. It is a
	// cascade stage, not a sampling replica; never charge for it twice.
	chain = uniqueStrings(chain)
	if len(chain) == 0 {
		return UpstreamResult{}, fmt.Errorf("cascade_budget requires target/candidates")
	}
	var last UpstreamResult
	for i, target := range chain {
		res := s.callTargetWithLease(ctx, target, APIChat, body, withFlowNode(r, fmt.Sprintf("stage_%d", i), "stage"), WorkClassEnhancement)
		s.metrics.RecordResult(ctx, decision.RouteName+"/cascade", target, res)
		last = res
		if cascadeResultAcceptable(res, body, decision.Route.Race) {
			return res, nil
		}
	}
	return last, nil
}

func (s *Server) movDualPathToolActing(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	actor := firstAvailable(decision.Route.Target, decision.Route.Candidates, []string{decision.Route.Aggregator})
	if actor == "" {
		return UpstreamResult{}, fmt.Errorf("dual_path_tool_acting requires actor target")
	}
	d := decision
	d.TargetNames = []string{actor}
	res := s.callWithFallback(ctx, body, d, APIChat, r)
	return res, nil
}

func (s *Server) movShadowEvaluation(ctx context.Context, r *http.Request, body map[string]any, decision RouteDecision) (UpstreamResult, error) {
	primary := firstAvailable(decision.Route.Target, decision.Route.Candidates, []string{decision.Route.Aggregator})
	if primary == "" {
		return UpstreamResult{}, fmt.Errorf("shadow_evaluation requires primary target")
	}
	d := decision
	d.TargetNames = []string{primary}
	res := s.callWithFallback(ctx, body, d, APIChat, r)
	// The protocol handler launches shadows after the selected response is available.
	return res, nil
}

func (s *Server) askJudgeToSelect(ctx context.Context, r *http.Request, body map[string]any, judgeTarget string, refs []referenceOutput, routeName string) string {
	if judgeTarget == "" {
		return ""
	}
	var b strings.Builder
	b.WriteString("Select the best candidate. Return JSON only: {\"target\":\"candidate-target\",\"reason\":\"...\"}.\n")
	if original := strings.TrimSpace(requestText(body, APIChat)); original != "" {
		b.WriteString("\nOriginal user request:\n")
		b.WriteString(truncateRunes(original, 2000))
		b.WriteString("\n")
	}
	for _, ref := range refs {
		b.WriteString("\n[target=")
		b.WriteString(ref.Target)
		b.WriteString("]\n")
		if ref.Err != "" {
			b.WriteString("ERROR: " + ref.Err + "\n")
		} else {
			b.WriteString(ref.Text + "\n")
		}
	}
	judgeBody := map[string]any{"model": judgeTarget, "stream": false, "temperature": 0, "response_format": map[string]any{"type": "json_object"}, "messages": []any{map[string]any{"role": "user", "content": b.String()}}}
	inheritProviderAPIKeys(judgeBody, body)
	res := s.callTargetWithLease(ctx, judgeTarget, APIChat, judgeBody, withFlowNode(r, "judge", "judge"), WorkClassEnhancement)
	s.metrics.RecordResult(ctx, routeName+"/judge", judgeTarget, res)
	if res.Err != nil || res.Status < 200 || res.Status >= 300 {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(res.Body, &obj); err != nil {
		return ""
	}
	text := extractChatText(obj)
	var parsed map[string]any
	if err := json.Unmarshal([]byte(extractJSONObject(text)), &parsed); err != nil {
		return ""
	}
	return stringFromAny(parsed["target"])
}

func firstUsableReference(refs []referenceOutput) referenceOutput {
	for _, ref := range refs {
		if ref.Err == "" && strings.TrimSpace(ref.Text) != "" {
			return ref
		}
	}
	return referenceOutput{}
}

func syntheticChatResult(targetName, model, text, route string) UpstreamResult {
	if model == "" {
		model = targetName
	}
	body, _ := json.Marshal(map[string]any{"id": randomID("chatcmpl_xrouter"), "object": "chat.completion", "created": 0, "model": model, "choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": text}, "finish_reason": "stop"}}, "xrouter": map[string]any{"route": route, "target": targetName, "synthetic": true}})
	return UpstreamResult{TargetName: targetName, Target: ResolvedTarget{Model: model}, Status: http.StatusOK, Headers: map[string]string{"Content-Type": "application/json"}, Body: body}
}

func withSystem(body map[string]any, prompt string) map[string]any {
	out := cloneTopLevelJSONMap(body)
	out["stream"] = false
	msgs, _ := out["messages"].([]any)
	out["messages"] = append([]any{map[string]any{"role": "system", "content": prompt}}, msgs...)
	return out
}

func cascadeResultAcceptable(res UpstreamResult, body map[string]any, cfg RaceConfig) bool {
	if !raceSucceeded(res) {
		return false
	}
	metrics := metricsFromResult(res, cfg)
	if raceLooksDegraded(metrics, cfg) {
		return false
	}
	if requestNeedsJSON(body) && !resultContainsJSONContent(res) {
		return false
	}
	return true
}

func resultContainsJSONContent(res UpstreamResult) bool {
	text := strings.TrimSpace(textFromResult(res))
	if text == "" {
		text = strings.TrimSpace(string(res.Body))
	}
	return containsValidJSONObject(text)
}

func containsValidJSONObject(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	if json.Valid([]byte(text)) {
		return true
	}
	start := strings.IndexByte(text, '{')
	end := strings.LastIndexByte(text, '}')
	if start < 0 || end < start {
		return false
	}
	return json.Valid([]byte(text[start : end+1]))
}

func textFromResult(res UpstreamResult) string {
	var obj map[string]any
	if err := json.Unmarshal(res.Body, &obj); err != nil {
		return strings.TrimSpace(string(res.Body))
	}
	return extractChatText(obj)
}

func verificationPassed(text string) bool {
	var parsed map[string]any
	if err := json.Unmarshal([]byte(extractJSONObject(text)), &parsed); err != nil {
		return false
	}
	for _, key := range []string{"pass", "passed", "ok"} {
		switch v := parsed[key].(type) {
		case bool:
			if v {
				return true
			}
		case string:
			if isTrueishVerificationValue(v) {
				return true
			}
		}
	}
	return false
}

func isTrueishVerificationValue(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "pass", "passed", "ok", "yes":
		return true
	default:
		return false
	}
}

func firstAvailable(first string, lists ...[]string) string {
	if strings.TrimSpace(first) != "" {
		return strings.TrimSpace(first)
	}
	for _, xs := range lists {
		for _, x := range xs {
			if strings.TrimSpace(x) != "" {
				return strings.TrimSpace(x)
			}
		}
	}
	return ""
}

func nthAvailable(n int, lists ...[]string) string {
	if n < 0 {
		return ""
	}
	seen := make(map[string]struct{})
	for _, list := range lists {
		for _, value := range list {
			value = strings.TrimSpace(value)
			if value == "" {
				continue
			}
			if _, exists := seen[value]; exists {
				continue
			}
			if n == 0 {
				return value
			}
			seen[value] = struct{}{}
			n--
		}
	}
	return ""
}

func consistencyKey(text string) string { return answerKey(text, true) }

// v1 一致性和 Map-Reduce 任务去重继续保留数字的原始表示。只有 v2 投票归一数值。
func answerKey(text string, numeric bool) string {
	var value any
	dec := json.NewDecoder(strings.NewReader(strings.TrimSpace(text)))
	dec.UseNumber()
	if json.Valid([]byte(text)) && dec.Decode(&value) == nil {
		if numeric {
			value = normalizeAnswerNumbers(value)
		}
		raw, _ := json.Marshal(value)
		return "json:" + string(raw)
	}
	return "text:" + strings.Join(strings.Fields(text), " ")
}

func normalizeAnswerNumbers(value any) any {
	switch v := value.(type) {
	case map[string]any:
		for k, item := range v {
			v[k] = normalizeAnswerNumbers(item)
		}
	case []any:
		for i, item := range v {
			v[i] = normalizeAnswerNumbers(item)
		}
	case json.Number:
		return normalizedDecimal(v)
	}
	return value
}

// 保留有效数字和十进制指数，不经过 float64，也不按指数展开大整数。
// 指数无法安全表示时保留原数，避免把不同答案误归为一组。
func normalizedDecimal(n json.Number) json.Number {
	mantissa := n.String()
	var exponent int64
	if i := strings.IndexAny(mantissa, "eE"); i >= 0 {
		power, err := strconv.ParseInt(mantissa[i+1:], 10, 64)
		if err != nil {
			return n
		}
		mantissa, exponent = mantissa[:i], power
	}
	sign := ""
	if strings.HasPrefix(mantissa, "-") {
		sign, mantissa = "-", mantissa[1:]
	}
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return "0"
	}
	coefficient := strings.TrimRight(digits, "0")
	shift := int64(len(digits) - len(coefficient) - len(fraction))
	if (shift > 0 && exponent > math.MaxInt64-shift) || (shift < 0 && exponent < math.MinInt64-shift) {
		return n
	}
	return json.Number(sign + coefficient + "e" + strconv.FormatInt(exponent+shift, 10))
}
