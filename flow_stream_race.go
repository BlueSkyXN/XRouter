package main

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// 流式选胜仅使用 HTTP 状态和首事件。完整输出、工具参数、格式与 usage
// 都无法在写出前验证，明确要求这些信号时不降级为首事件竞速。
func validateStreamRace(route RouteConfig, body map[string]any, kind APIKind) error {
	cfg := defaultRaceConfig(route.Race)
	defaults := defaultRaceConfig(RaceConfig{})
	if cfg.Selection != "fastest_acceptable" && !(route.Flow == "hedged_race_v1" && cfg.Selection == "") {
		return errors.New("streaming race requires fastest_acceptable selection")
	}
	if cfg.MinVisibleTokens > 0 || cfg.BoundaryStart != defaults.BoundaryStart || cfg.BoundaryStep != defaults.BoundaryStep ||
		cfg.BoundaryTolerance != 0 || cfg.BoundaryPenalty != defaults.BoundaryPenalty || cfg.IncompletePenalty != defaults.IncompletePenalty ||
		cfg.VisibleWeight != defaults.VisibleWeight || cfg.OutputWeight != defaults.OutputWeight || cfg.LatencyWeight > 0 ||
		cfg.ReasoningWeight > 0 || cfg.IncludeDebug || route.Judge.Enabled || len(cfg.Efforts) > 0 {
		return errors.New("configured race guards, variants or ranking require stream=false")
	}
	extra, _ := body["extra_body"].(map[string]any)
	if requestNeedsTools(body) || requestNeedsJSON(body) || body["functions"] != nil || body["function_call"] != nil || body["plugins"] != nil ||
		requestNeedsTools(extra) || requestNeedsJSON(extra) || extra["functions"] != nil || extra["function_call"] != nil || extra["plugins"] != nil {
		return errors.New("tool or structured-output race checks require stream=false")
	}
	if kind == APIResponses && (responsesRequiresNativeState(body) || body["prompt"] != nil || getBool(body, "background") || getBool(body, "store")) {
		return errors.New("streaming race requires stateless Responses input")
	}
	return nil
}

func (s *Server) streamRace(w http.ResponseWriter, r *http.Request, body map[string]any, kind APIKind, plan *TypedPlan) UpstreamResult {
	ctx := r.Context()
	limit := min(len(plan.Nodes), s.scheduler.RemainingCalls(scheduleID(ctx)))
	if limit <= 0 {
		return UpstreamResult{Err: ErrRequestBudget}
	}
	type outcome struct {
		index  int
		result UpstreamResult
	}
	finished := make(chan outcome)
	ready := make(chan int)
	commit := make(chan struct{})
	active := make(map[int]context.CancelFunc)
	start := func(i int) {
		attempt, cancel := context.WithCancel(ctx)
		active[i] = cancel
		go func() {
			defer cancel()
			// 无缓冲通道只接收一次。交回写权前，协调者先取消所有其他请求。
			gate := func() error {
				select {
				case ready <- i:
					<-commit
					return attempt.Err()
				case <-attempt.Done():
					return attempt.Err()
				}
			}
			res := s.streamFlowNode(w, r.WithContext(attempt), body, kind, plan.RouteID, plan.Nodes[i], gate)
			finished <- outcome{i, res}
		}()
	}
	allowed := limit
	var hedge <-chan time.Time
	if plan.FlowID == "hedged_race_v1" && limit > 1 {
		allowed = 1
		delay := plan.Route.HedgeThresholdMS
		if delay <= 0 {
			delay = 750
		}
		timer := time.NewTimer(time.Duration(delay) * time.Millisecond)
		defer timer.Stop()
		hedge = timer.C
	}

	next, winner := 0, -1
	// 失败正文只保留一份。优先真实 HTTP 错误，同类按配置顺序选择。
	var failure UpstreamResult
	bestRank, bestIndex := 0, limit
selectWriter:
	for ctx.Err() == nil {
		for next < allowed && len(active) < plan.MaxParallel && ctx.Err() == nil {
			start(next)
			next++
		}
		if len(active) == 0 && hedge == nil {
			break
		}
		select {
		case winner = <-ready:
			break selectWriter
		case f := <-finished:
			delete(active, f.index)
			rank := 1
			if f.result.UpstreamAttempted {
				rank = 2
			}
			if f.result.Status >= 300 && f.result.Err == nil {
				rank = 3
			}
			if rank > bestRank || (rank == bestRank && f.index < bestIndex) {
				failure, bestRank, bestIndex = f.result, rank, f.index
			}
			if f.result.Status >= 300 && !retryableStatus(f.result.Status) {
				// 普通客户端错误不触发新的派发。已经在跑的其他候选仍可完成强校验。
				allowed, hedge = next, nil
			}
		case <-hedge:
			allowed, hedge = limit, nil
		case <-ctx.Done():
			break selectWriter
		}
	}
	for i, cancel := range active {
		if i != winner {
			cancel()
		}
	}
	close(commit)
	var selected UpstreamResult
	// HTTP handler 返回前收齐所有终态，确保调用日志和租约已结清。
	for len(active) > 0 {
		f := <-finished
		delete(active, f.index)
		if f.index == winner {
			selected = f.result
		}
	}
	if winner >= 0 {
		return selected
	}
	if ctx.Err() != nil {
		return UpstreamResult{Err: ctx.Err()}
	}
	return failure
}
