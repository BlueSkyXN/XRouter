package main

import (
	"errors"
	"time"
)

// 扩展只处理协议数据或纯规划。网络、准入、预算、日志、取消和写权都留在 Core。
type ProviderAdapter struct {
	Prepare    func(map[string]any, ResolvedTarget, ResolvedEndpoint, APIKind) map[string]any
	Supports   func(ResolvedTarget, ResolvedEndpoint, APIKind) bool
	Capture    func(time.Time) *streamUsageCapture
	UsageTotal func([]byte) *int64
	Retryable  func(int) bool
}

type RoutingProbe struct {
	Request func(map[string]any, RouteConfig, []string) map[string]any
	// 空 map 表示弃权，候选范围由路由器传入。
	Scores func([]byte, []string) map[string]float64
}

type ResponseGuard struct {
	FirstEvent func(APIKind, string, []byte) bool
	Verdict    func(raceMetrics, RaceConfig) string
}

type FlowCompiler func(*PurePlanner, *TypedPlan, RouteConfig, *ModelRoutingResult, PlannerMode)

type staticExtensions struct {
	Provider   ProviderAdapter
	Judge      RoutingProbe
	Guard      ResponseGuard
	NewSink    func() EventSink
	CompileMoV FlowCompiler
}

// 固定类型的静态注册表按值返回。只有修改源码并重新构建才能替换这些实现，
// 配置与请求均不能注册处理器。兼容服务继续共用同一个 OpenAI HTTP 协议适配器。
func linkedExtensions() staticExtensions {
	return staticExtensions{
		Provider: ProviderAdapter{
			Prepare: prepareBodyForTarget, Supports: openAIProtocolSupported,
			Capture: newStreamUsageCapture, UsageTotal: openAIUsageTotal, Retryable: openAIRetryableStatus,
		},
		Judge:      RoutingProbe{Request: buildJudgeRouterBody, Scores: judgeEvidence},
		Guard:      ResponseGuard{FirstEvent: validFirstEvent, Verdict: raceGuardVerdict},
		NewSink:    func() EventSink { return NewBoundedRecordingSink(4096) },
		CompileMoV: (*PurePlanner).compileMoVPlan,
	}
}

func (e staticExtensions) validate() error {
	switch {
	case e.Provider.Prepare == nil || e.Provider.Supports == nil || e.Provider.Capture == nil || e.Provider.UsageTotal == nil || e.Provider.Retryable == nil:
		return errors.New("incomplete static provider adapter")
	case e.Judge.Request == nil || e.Judge.Scores == nil:
		return errors.New("incomplete static routing probe")
	case e.Guard.FirstEvent == nil || e.Guard.Verdict == nil:
		return errors.New("incomplete static response guard")
	case e.NewSink == nil:
		return errors.New("missing static event sink")
	case e.CompileMoV == nil:
		return errors.New("missing static flow compiler")
	}
	return nil
}
