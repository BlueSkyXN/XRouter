package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// ========== TASK-008 Event Correlation and Privacy Tests (VAL-020~023) ==========

// VAL-022: Streaming/cancel produces terminal events.
// This is tested indirectly through integration tests; here we verify the
// event structure and factory functions.

// VAL-020: All events share the same request_id.
func TestEventCorrelationSharedRequestID(t *testing.T) {
	requestID := "req_test_123"

	reqEvent := NewRequestEvent(requestID, "started", "route-1", "gpt-4")
	decEvent := NewDecisionEvent(requestID, "route-1", "gpt-4")
	planEvent := NewPlanEvent(requestID, "plan-1", "route-1")
	attEvent := NewAttemptEvent(requestID, "att-1", "primary", "target-1")
	evalEvent := NewEvaluationEvent(requestID, "judge_select", "target-1")

	if reqEvent.RequestID != requestID {
		t.Fatalf("RequestEvent request_id mismatch: %s", reqEvent.RequestID)
	}
	if decEvent.RequestID != requestID {
		t.Fatalf("DecisionEvent request_id mismatch: %s", decEvent.RequestID)
	}
	if planEvent.RequestID != requestID {
		t.Fatalf("PlanEvent request_id mismatch: %s", planEvent.RequestID)
	}
	if attEvent.RequestID != requestID {
		t.Fatalf("AttemptEvent request_id mismatch: %s", attEvent.RequestID)
	}
	if evalEvent.RequestID != requestID {
		t.Fatalf("EvaluationEvent request_id mismatch: %s", evalEvent.RequestID)
	}
}

// VAL-023: Events must not contain prompt, messages, tool arguments, or secrets.
func TestEventPrivacyNoSensitiveData(t *testing.T) {
	requestID := "req_privacy_test"

	// Create all event types and serialize to JSON.
	events := []any{
		NewRequestEvent(requestID, "started", "route-1", "gpt-4"),
		NewDecisionEvent(requestID, "route-1", "gpt-4"),
		NewPlanEvent(requestID, "plan-1", "route-1"),
		NewAttemptEvent(requestID, "att-1", "primary", "target-1"),
		NewEvaluationEvent(requestID, "verifier", "target-1"),
	}

	sensitivePatterns := []string{
		"sk-", "secret", "password", "bearer",
		"prompt", "messages", "instructions",
		"tool_arguments", "tool_results",
	}

	for i, event := range events {
		data, err := json.Marshal(event)
		if err != nil {
			t.Fatalf("event %d: marshal failed: %v", i, err)
		}
		jsonStr := string(data)

		for _, pattern := range sensitivePatterns {
			if strings.Contains(strings.ToLower(jsonStr), pattern) {
				t.Errorf("event %d: JSON contains sensitive pattern %q: %s", i, pattern, jsonStr)
			}
		}
	}
}

// VAL-023: BoundedRecordingSink drops events when full and tracks drop count.
func TestBoundedRecordingSinkDropsWhenFull(t *testing.T) {
	sink := NewBoundedRecordingSink(3)

	// Fill to capacity.
	sink.Emit("event-1")
	sink.Emit("event-2")
	sink.Emit("event-3")

	if len(sink.Events()) != 3 {
		t.Fatalf("expected 3 events, got %d", len(sink.Events()))
	}
	if sink.Dropped() != 0 {
		t.Fatalf("expected 0 dropped, got %d", sink.Dropped())
	}

	// Additional events should be dropped.
	sink.Emit("event-4")
	sink.Emit("event-5")

	if len(sink.Events()) != 3 {
		t.Fatalf("expected 3 events after overflow, got %d", len(sink.Events()))
	}
	if sink.Dropped() != 2 {
		t.Fatalf("expected 2 dropped, got %d", sink.Dropped())
	}
}

// VAL-023: BoundedRecordingSink does not block on failure.
func TestBoundedRecordingSinkNonBlocking(t *testing.T) {
	sink := NewBoundedRecordingSink(1)
	sink.Emit("event-1")
	sink.Emit("event-2") // Should be dropped, not block.

	// Verify we can still access events after overflow.
	events := sink.Events()
	if len(events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(events))
	}
}

// VAL-020: Request event has required fields.
func TestRequestEventRequiredFields(t *testing.T) {
	evt := NewRequestEvent("req-1", "started", "route-1", "gpt-4")

	if evt.Schema != "xrouter.event.v1" {
		t.Fatalf("expected schema xrouter.event.v1, got %s", evt.Schema)
	}
	if evt.EventType != "request" {
		t.Fatalf("expected event_type request, got %s", evt.EventType)
	}
	if evt.EventID == "" {
		t.Fatal("event_id should not be empty")
	}
	if evt.Phase != "started" {
		t.Fatalf("expected phase started, got %s", evt.Phase)
	}
	if evt.Timestamp.IsZero() {
		t.Fatal("timestamp should not be zero")
	}
}

// VAL-021: Attempt event has work_class and target/account/provider.
func TestAttemptEventFields(t *testing.T) {
	evt := NewAttemptEvent("req-1", "att-1", "primary", "target-1")

	if evt.AttemptID != "att-1" {
		t.Fatalf("expected attempt_id att-1, got %s", evt.AttemptID)
	}
	if evt.AttemptType != "primary" {
		t.Fatalf("expected attempt_type primary, got %s", evt.AttemptType)
	}
	if evt.TargetID != "target-1" {
		t.Fatalf("expected target_id target-1, got %s", evt.TargetID)
	}
}
