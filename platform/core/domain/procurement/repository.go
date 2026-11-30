package procurement

import (
	"context"
	"time"

	m "grad/platform/internal/workbenchmodel"
)

// RunStore scopes drafts and runs to one workbench. ClaimRun and SaveRun form a
// lease boundary for work that calls peers or the model without a transaction.
type RunStore interface {
	Write(context.Context, func(context.Context) error) error
	AddDraft(context.Context, string, Draft) error
	Draft(context.Context, string, string) (Draft, error)
	UpdateDraft(context.Context, string, int64, Draft) (bool, error)
	LockDraft(context.Context, string, string) (Draft, *string, error)
	AddRun(context.Context, string, Run) error
	Run(context.Context, string, string) (Run, error)
	Runs(context.Context, string) ([]Run, error)
	Traces(context.Context, string) ([]ToolTrace, error)
	AddTrace(context.Context, string, ToolTrace) error
	Control(context.Context, string, string) (m.Control, error)
	AddControl(context.Context, m.Control) error
	PendingControls(context.Context) ([]m.Control, error)
	CompleteControl(context.Context, string, string) error
	PendingRuns(context.Context) ([]m.RunKey, error)
	ClaimRun(context.Context, string, string, bool, time.Duration) (Run, string, error)
	SaveRun(context.Context, string, string, Run) error
	ReleaseRun(context.Context, string, string, string) error
}
