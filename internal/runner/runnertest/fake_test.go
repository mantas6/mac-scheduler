package runnertest_test

import (
	"errors"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mantas6/mac-scheduler/internal/runner"
	"github.com/mantas6/mac-scheduler/internal/runner/runnertest"
)

func TestFakeInBubble(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := runnertest.NewFake()
		p, err := f.Start(runner.Spec{Unit: "backup", Command: "true"})
		if err != nil {
			t.Fatal(err)
		}
		fp := <-f.Starts
		if fp.Spec.Unit != "backup" || runner.Process(fp) != p {
			t.Fatalf("Starts got %+v", fp)
		}
		go func() {
			time.Sleep(time.Minute)
			fp.Exit(0)
		}()
		synctest.Wait()
		select {
		case <-p.Done():
			t.Fatal("done before Exit")
		default:
		}
		<-p.Done()
		res := p.Result()
		if !res.Success() || res.Unit != "backup" || res.Pid != p.Pid() {
			t.Fatalf("result = %+v", res)
		}
		if d := res.EndedAt.Sub(res.StartedAt); d != time.Minute {
			t.Fatalf("ran for %v, want 1m of bubble time", d)
		}
	})
}

func TestFakeStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := runnertest.NewFake()
		p, _ := f.Start(runner.Spec{Unit: "web"})
		fp := <-f.Starts
		go func() {
			<-fp.Stopped
			time.Sleep(time.Second)
			fp.ExitSignal(syscall.SIGTERM)
		}()
		p.Stop()
		p.Stop()
		<-p.Done()
		res := p.Result()
		if res.Reason != runner.Stopped || res.Signal != syscall.SIGTERM || res.ExitCode != -1 {
			t.Fatalf("result = %+v", res)
		}
		fp.Exit(0) // ignored after the first exit
		if p.Result() != res {
			t.Fatal("second exit changed the result")
		}
	})
}

func TestFakeExitAfterStopIsStopped(t *testing.T) {
	f := runnertest.NewFake()
	p, _ := f.Start(runner.Spec{})
	fp := <-f.Starts
	p.Stop()
	fp.Exit(0)
	<-p.Done()
	if res := p.Result(); res.Reason != runner.Stopped || res.Success() {
		t.Fatalf("result = %+v", res)
	}
}

func TestFakeStartErr(t *testing.T) {
	f := runnertest.NewFake()
	f.StartErr = func(s runner.Spec) error {
		if s.Unit == "bad" {
			return errors.New("no such directory")
		}
		return nil
	}
	if p, err := f.Start(runner.Spec{Unit: "bad"}); err == nil || p != nil {
		t.Fatalf("Start = %v, %v; want error", p, err)
	}
	if _, err := f.Start(runner.Spec{Unit: "good"}); err != nil {
		t.Fatal(err)
	}
	if fp := <-f.Starts; fp.Spec.Unit != "good" {
		t.Fatalf("Starts got %q", fp.Spec.Unit)
	}
	if len(f.Starts) != 0 {
		t.Fatal("failed start was reported")
	}
}

func TestFakeConcurrent(t *testing.T) {
	f := runnertest.NewFake()
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			p, err := f.Start(runner.Spec{})
			if err != nil {
				t.Error(err)
				return
			}
			p.Stop()
			_ = p.Result()
		})
	}
	pids := map[int]bool{}
	for range 32 {
		fp := <-f.Starts
		wg.Go(func() { fp.Exit(1) })
		wg.Go(func() { fp.ExitSignal(syscall.SIGKILL) })
		if pids[fp.Pid()] {
			t.Errorf("duplicate pid %d", fp.Pid())
		}
		pids[fp.Pid()] = true
	}
	wg.Wait()
}
