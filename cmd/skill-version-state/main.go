// skill-version-state performs explicit metadata preparation/cutover. It does
// not apply migrations, deploy replicas or certify that old writers are drained.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/verdantflarehub/verdantflare-service-control/internal/store"
)

func main() {
	action := flag.String("action", "status", "status, prepare, activate, pause, resume, abort-unapplied")
	baseline := flag.String("expected-baseline", "", "prepared baseline SHA-256 required for activation")
	drained := flag.Bool("old-writers-drained", false, "operator assertion after replica/task drain evidence")
	taskID := flag.String("task-id", "", "exact skill task ID for operator-only abort")
	requestID := flag.String("request-id", "", "exact original request ID for operator-only abort")
	reason := flag.String("reason", "", "audited reason for operator-only abort")
	flag.Parse()
	url := os.Getenv("CONTROL_DATABASE_URL")
	if url == "" {
		fail("CONTROL_DATABASE_URL is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	// Historical OpenPostgres bootstrap behavior is retained, not represented
	// as role separation. New v4 schema is checked read-only and never auto-DDL.
	repo, err := store.OpenPostgres(url, 2, 2, time.Now().UTC())
	if err != nil {
		fail("open repository failed")
	}
	defer repo.Close()
	if err = repo.CheckSkillVersionStorage(ctx); err != nil {
		fail("skill version schema is not ready; apply additive migration first")
	}
	var state store.SkillVersionState
	switch *action {
	case "status":
		state, err = repo.SkillVersionState(ctx)
	case "prepare":
		state, err = repo.PrepareSkillVersions(ctx)
	case "activate":
		state, err = repo.ActivateSkillVersions(ctx, *baseline, *drained)
	case "pause":
		state, err = repo.PauseSkillVersionWrites(ctx, true)
	case "resume":
		state, err = repo.PauseSkillVersionWrites(ctx, false)
	case "abort-unapplied":
		var task any
		task, err = repo.AbortUnappliedSkillUpdate(ctx, *taskID, *requestID, *reason, *drained)
		if err != nil {
			fail("unapplied task abort refused; inspect controlled diagnostics")
		}
		if json.NewEncoder(os.Stdout).Encode(task) != nil {
			fail("write task summary failed")
		}
		return
	default:
		fail("unsupported action")
	}
	if err != nil {
		// Business errors are safe, database/network errors may contain hosts.
		fail("operation failed; inspect controlled server diagnostics")
	}
	if json.NewEncoder(os.Stdout).Encode(state) != nil {
		fail("write summary failed")
	}
}

func fail(message string) { fmt.Fprintln(os.Stderr, message); os.Exit(1) }
