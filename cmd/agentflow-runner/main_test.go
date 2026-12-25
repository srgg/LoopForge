package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMain lets a test start this binary as the runner itself.
func TestMain(m *testing.M) {
	if os.Getenv("AGENTFLOW_RUNNER_RUN_MAIN") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestRunnerRegistersWithItsTokenAndHidesTheVariableFromCommandsItStarts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the probed CLI is a shell script")
	}
	cases := []struct {
		name string
		flag []string
		want string
	}{
		{"environment", nil, "shared-token"},
		{"flag over environment", []string{"-token", "bind-code"}, "bind-code"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			seen := filepath.Join(dir, "seen")
			// Runtime detection runs `claude --version` with the runner's environment before it registers.
			cli := "#!/bin/sh\nif [ -n \"${AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN+set}\" ]; then echo inherited; else echo clean; fi >>" + seen + "\necho 1.0.0\n"
			if err := os.WriteFile(filepath.Join(dir, "claude"), []byte(cli), 0o755); err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var presented []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/runners/register") {
					mu.Lock()
					presented = append(presented, r.Header.Get("X-Bootstrap-Token"))
					mu.Unlock()
				}
				http.Error(w, "refused", http.StatusUnauthorized)
			}))
			defer server.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			args := append([]string{"-server", server.URL, "-state", filepath.Join(dir, "state.json"), "-auto-update=false"}, tc.flag...)
			cmd := exec.CommandContext(ctx, os.Args[0], args...)
			cmd.Dir = dir
			cmd.Env = []string{"AGENTFLOW_RUNNER_RUN_MAIN=1", "AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN=shared-token",
				"HOME=" + dir, "PATH=" + dir + string(os.PathListSeparator) + "/usr/bin:/bin"}
			output, _ := cmd.CombinedOutput() // the refused registration ends it
			probes, _ := os.ReadFile(seen)
			mu.Lock()
			defer mu.Unlock()
			if !strings.Contains(string(probes), "clean") || strings.Contains(string(probes), "inherited") ||
				len(presented) == 0 || presented[0] != tc.want {
				t.Fatalf("probed CLI saw %q, registration presented %q; want only clean, %q\nrunner output:\n%s",
					probes, presented, tc.want, output)
			}
		})
	}
}

func TestStartupTokenTakesTheTokenFromEachSourceAndLeavesNoneForChildProcesses(t *testing.T) {
	cases := []struct {
		name, flag, env, dotEnv, wantToken, wantInherited string
	}{
		{"flag", "bind-code", "", "", "bind-code", ""},
		{"environment", "", "shared-token", "", "shared-token", "shared-token"},
		{".env", "", "", "dotenv-token", "dotenv-token", ""},
		{"flag over environment", "bind-code", "shared-token", "", "bind-code", "shared-token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if tc.dotEnv != "" {
				if err := os.WriteFile(".env", []byte("AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN="+tc.dotEnv+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN", tc.env)
			token, inherited := startupToken(tc.flag)
			_, left := os.LookupEnv("AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN")
			if token != tc.wantToken || inherited != tc.wantInherited || left {
				t.Errorf("startupToken(%q) = %q, %q, still in environment %v; want %q, %q, false",
					tc.flag, token, inherited, left, tc.wantToken, tc.wantInherited)
			}
		})
	}
}

func TestRestartEnvironmentCarriesTheTokenOnlyWhenTheProcessStartedWithIt(t *testing.T) {
	t.Setenv("AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN", "")
	os.Unsetenv("AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN")
	for inherited, want := range map[string]int{"": 0, "shared-token": 1} {
		count := 0
		for _, entry := range restartEnvironment(inherited) {
			if entry == "AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN="+inherited {
				count++
			}
		}
		if count != want {
			t.Errorf("restartEnvironment(%q) holds the token %d times, want %d", inherited, count, want)
		}
	}
}

func TestConcurrencyFromEnv(t *testing.T) {
	cases := []struct {
		env  string
		want int
	}{
		{"", 3},
		{"   ", 3},
		{"5", 5},
		{" 7 ", 7},
		{"0", 3},
		{"-2", 3},
		{"abc", 3},
	}
	for _, tc := range cases {
		t.Setenv("AGENTFLOW_RUNNER_CONCURRENCY", tc.env)
		if got := concurrencyFromEnv(3); got != tc.want {
			t.Errorf("concurrencyFromEnv(3) with env %q = %d, want %d", tc.env, got, tc.want)
		}
	}
}

func TestParseLabels(t *testing.T) {
	cases := []struct {
		raw  string
		want []string
	}{
		{"", nil},
		{" , ,", nil},
		{"gpu", []string{"gpu"}},
		{" gpu , linux,,arm64 ", []string{"gpu", "linux", "arm64"}},
	}
	for _, tc := range cases {
		if got := parseLabels(tc.raw); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("parseLabels(%q) = %#v, want %#v", tc.raw, got, tc.want)
		}
	}
}
