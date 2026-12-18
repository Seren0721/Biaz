package agent

import (
	"context"
	"testing"
	"time"
)

func TestSideQuestionUsesDedicatedModelSlotWithoutStarvingBehindMainTask(t *testing.T) {
	mainSpec := Spec{Database: "/tmp/baiz-pool-test.sqlite", TaskID: "task-pool-1", RoleID: "orchestrator", Concurrency: 1}
	mainPool, releaseMain := borrowModelPool(mainSpec)
	defer releaseMain()

	releaseSlot, err := mainPool.Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer releaseSlot()

	// Another worker sharing the main task pool blocks when concurrency=1 is full.
	blockedCtx, cancelBlocked := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancelBlocked()
	subPool, releaseSub := borrowModelPool(Spec{Database: mainSpec.Database, TaskID: mainSpec.TaskID, RoleID: "reverse-expert", Concurrency: 1})
	defer releaseSub()
	if _, err := subPool.Acquire(blockedCtx); err == nil {
		t.Fatal("expected subagent sharing main task pool to wait when slot is occupied")
	}

	// Side-question on the exact same task acquires its dedicated lane immediately.
	sideCtx, cancelSide := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancelSide()
	sidePool, releaseSide := borrowModelPool(Spec{Database: mainSpec.Database, TaskID: mainSpec.TaskID, RoleID: "side-question", Concurrency: 1})
	defer releaseSide()
	releaseSideSlot, err := sidePool.Acquire(sideCtx)
	if err != nil {
		t.Fatalf("side-question starved behind main task pool: %v", err)
	}
	releaseSideSlot()
}
