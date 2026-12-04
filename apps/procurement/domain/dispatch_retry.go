package domain

// DispatchRetryTarget identifies the dispatched phase, its existing grant and
// the failed retry round. A new round can only start for this exact target.
type DispatchRetryTarget struct {
	RunID   string `json:"runId"`
	TaskID  string `json:"taskId"`
	Actor   string `json:"actor"`
	GrantID string `json:"grantId"`
	Phase   string `json:"phase"`
	Round   int64  `json:"round"`
}

func (d Dispatch) RetryTarget() DispatchRetryTarget {
	return DispatchRetryTarget{RunID: d.RunID, TaskID: d.TaskID, Actor: d.Actor, GrantID: d.GrantID,
		Phase: d.Phase, Round: d.Attempts.Round}
}
