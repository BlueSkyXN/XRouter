package main

import "net/http"

func (s *Server) journalStatus() any {
	if s.journal == nil {
		return nil
	}
	j := s.journal
	j.mu.Lock()
	defer j.mu.Unlock()
	status := map[string]any{"producer_id": j.state.ProducerID, "last_sequence": j.last, "acknowledged": j.state.Ack, "bytes": j.used, "max_bytes": j.maxBytes, "pending": len(j.pending)}
	if j.err != nil {
		status["error"] = "persistent call journal I/O failed; repair storage and restart before new dispatch"
	}
	return status
}

func (s *Server) beginJournal(l *Lease, r *http.Request) error {
	if s.journal == nil {
		return nil
	}
	record := CallRecord{RequestID: requestIDFromContext(r), AttemptID: l.AttemptID, RuntimeRevision: s.runtime().RevisionID, TargetID: l.TargetID, AccountID: l.AccountID, ProviderID: l.ProviderID, WorkClass: l.WorkClass}
	trace := requestTrace(r)
	record.PlanID, record.NodeID = trace.planID, trace.nodeID
	if s.access != nil {
		record.AppID = s.access.AppID
		record.ServiceID = s.access.ServiceID
	}
	return s.journal.Begin(record)
}
