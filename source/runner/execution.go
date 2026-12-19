package runner

import (
	"context"
	"strconv"

	"go.vipengele.org/commons/execctx"

	hatua "hatua.dev/go"
)

// The properties a run's execution contexts carry. Every value is identity, an
// id, a name or a number, and never a trigger payload, a Step's input or
// output, or the text of an error: the properties are written to every log
// record made under the context.
var (
	runIDKey           = execctx.NewKey[string]("run_id")
	workflowKey        = execctx.NewKey[string]("workflow")
	workflowVersionKey = execctx.NewKey[string]("workflow_version")
	triggerKey         = execctx.NewKey[string]("trigger")
	stepKey            = execctx.NewKey[string]("step")
	attemptProp        = execctx.NewKey[int]("attempt")
)

// enterRun starts the execution context of the run runID of def, a child of
// ctx, and returns the function that closes it. The run's trigger is set once
// it is known.
func enterRun(ctx context.Context, def hatua.Definition, runID string) (context.Context, func()) {
	ctx, end := execctx.Entry(ctx)
	runIDKey.Set(ctx, runID)
	workflowKey.Set(ctx, def.ID)
	workflowVersionKey.Set(ctx, strconv.Itoa(def.Version))
	return ctx, end
}
