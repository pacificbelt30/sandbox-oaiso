package taskboard

import (
	"context"
	"errors"
	"os"
	"reflect"
	"testing"
)

func assertUnchangedSync(t *testing.T, s *Service, task Task) {
	t.Helper()
	before, err := os.Stat(s.Store.path())
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got, err := s.Sync(t.Context(), task.ID)
		if err != nil || !reflect.DeepEqual(got, task) {
			t.Fatalf("unexpected sync result: %v, %+v", err, got)
		}
	}
	after, err := os.Stat(s.Store.path())
	if err != nil || !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("unchanged sync rewrote the board: %v", err)
	}
}

func TestSyncWritesOnlyTransitions(t *testing.T) {
	s, task := fixture(t)
	assertUnchangedSync(t, s, task)
	a, _ := Current(task)
	f := s.Runtime.(*fakeRuntime)
	update := func(name string, edit func(*RuntimeState)) {
		t.Helper()
		state := f.states[name]
		edit(&state)
		f.states[name] = state
		f.states[state.ID] = state
		got, err := s.Sync(t.Context(), task.ID)
		if err != nil || !got.Updated.After(task.Updated) {
			t.Fatalf("transition not saved: %v, %+v", err, got)
		}
		task, err = s.Store.Get(task.ID)
		if err != nil || !reflect.DeepEqual(task, got) {
			t.Fatalf("saved state differs: %v, %+v", err, task)
		}
		assertUnchangedSync(t, s, task)
	}
	update(a.Name, func(st *RuntimeState) { st.ID = "recovered-worker" })
	update(a.Name, func(st *RuntimeState) { st.Running = false })
	a, _ = Current(task)
	if !a.Released || a.Worker != "recovered-worker" || a.ExitCode == nil || *a.ExitCode != 0 {
		t.Fatalf("lost completion: %+v", a)
	}
	var err error
	task, err = s.Test(t.Context(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	a, _ = Current(task)
	assertUnchangedSync(t, s, task)
	update(a.TestName, func(st *RuntimeState) { st.Running = false; st.ExitCode = 7 })
	update(a.TestName, func(st *RuntimeState) { st.ExitCode = 8 })
	a, _ = Current(task)
	if !a.TestReleased || a.TestState != "failed" || a.TestExit == nil || *a.TestExit != 8 {
		t.Fatalf("lost verification result: %+v", a)
	}
	task, err = s.Store.Update(task.ID, func(task *Task) error {
		task.State = "accepted"
		task.AcceptedBranch = "saved"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	assertUnchangedSync(t, s, task)
	task, err = s.Store.Update(task.ID, func(task *Task) error {
		*task.Attempts[0].TestExit = 9
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := s.Store.Get(task.ID)
	if err != nil || *stored.Attempts[0].TestExit != 9 {
		t.Fatal("in-place exit change lost", err)
	}
}

type duringInspect struct {
	Runtime
	change func()
}

func (r duringInspect) Inspect(ctx context.Context, name string) (RuntimeState, error) {
	st, err := r.Runtime.Inspect(ctx, name)
	r.change()
	return st, err
}

func TestSyncRechecksAttemptAndPreservesConcurrentEdits(t *testing.T) {
	s, task := fixture(t)
	edit := func(fn func(*Task)) {
		s.Runtime = duringInspect{Runtime: s.Runtime, change: func() {
			if _, err := s.Store.Update(task.ID, func(v *Task) error { fn(v); return nil }); err != nil {
				t.Fatal(err)
			}
		}}
	}
	edit(func(v *Task) { v.Spec.Title = "renamed" })
	got, err := s.Sync(t.Context(), task.ID)
	if err != nil || got.Spec.Title != "renamed" {
		t.Fatal("stale task returned", err, got.Spec.Title)
	}
	edit(func(v *Task) { v.Attempts[0].TestName = "another-verification" })
	if _, err := s.Sync(t.Context(), task.ID); err == nil {
		t.Fatal("stale attempt accepted")
	}
	got, err = s.Store.Get(task.ID)
	if err != nil || got.Attempts[0].TestName != "another-verification" || got.Spec.Title != "renamed" {
		t.Fatal("concurrent edit overwritten", err, got)
	}
}

func TestNoOpUpdateStillChecksPrivateLockAndCallback(t *testing.T) {
	s, task := fixture(t)
	errTest := errors.New("cannot update")
	got, err := s.Store.Update(task.ID, func(v *Task) error {
		v.Spec.Title = "discarded"
		return errTest
	})
	if !errors.Is(err, errTest) || got.ID != "" {
		t.Fatal("failed update returned an uncommitted task", err)
	}
	if stored, err := s.Store.Get(task.ID); err != nil || stored.Spec.Title != task.Spec.Title {
		t.Fatal("failed update changed task", err)
	}
	if err := os.Chmod(s.Store.path()+".lock", 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Sync(t.Context(), task.ID); err == nil {
		t.Fatal("unsafe lock ignored on unchanged sync")
	}
}
