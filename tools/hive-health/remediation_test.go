package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

var allAdviceKinds = []string{"reachability", "deep-health", "ready", "github-auth", "governor", "governor-stalled",
	"needs-login", "crash-loop", "blocked", "agent-down", "crash-loop-operator", "provider-blocked", "system-alert",
	"kick-stale", "no-output", "stall", "not-producing", "not-ready", "kick-refused", "hub-heartbeat", "hub-snapshot",
	"github-rate-limit", "backlog-spike", "auth-tier", "model-discovery", "model-drift"}

func joinAdvice(a Advice) string {
	return strings.Join(append(append([]string{}, a.Diagnose...), a.Human...), "\n")
}

func TestAdviceComposeTargetHasNoKubernetes(t *testing.T) {
	h := HiveReport{Name: "school", URL: "https://school.tunaos.org", Namespace: "hive", Container: "hives-school-1"}
	for _, k := range allAdviceKinds {
		text := joinAdvice(adviceFor(k, h))
		for _, bad := range []string{"kubectl", "deploy/hive", "CronJob", "cronjob"} {
			if strings.Contains(text, bad) {
				t.Errorf("kind %q: Compose advice mentions %q:\n%s", k, bad, text)
			}
		}
	}
	text := joinAdvice(adviceFor("reachability", h))
	for _, want := range []string{"docker ps --filter name=hives-school-1", "docker logs hives-school-1 --tail=200", "df -h /srv/hives", "free -m"} {
		if !strings.Contains(text, want) {
			t.Errorf("reachability advice lacks %q:\n%s", want, text)
		}
	}
	if got := joinAdvice(adviceFor("governor", h)); !strings.Contains(got, "docker logs hives-school-1 --since=1h") {
		t.Errorf("governor advice lacks docker logs: %s", got)
	}
}

func TestAdviceNamespaceOnlyTargetUnchanged(t *testing.T) {
	raw, err := os.ReadFile("testdata/advice_kubernetes.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]Advice
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	h := HiveReport{Name: "reilly", URL: "https://hive.reilly.asia", Namespace: "hive-hanthor"}
	for _, k := range allAdviceKinds {
		got, _ := json.Marshal(adviceFor(k, h))
		exp, _ := json.Marshal(want[k])
		if string(got) != string(exp) {
			t.Errorf("kind %q changed for a namespace-only target:\n got %s\nwant %s", k, got, exp)
		}
	}
}

func TestShippedComposeTargetsHaveContainer(t *testing.T) {
	cfg, err := LoadConfig("targets.json")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"school": "hives-school-1", "reef": "hives-reef-1", "reilly": ""}
	for _, tg := range cfg.Hives {
		if tg.Container != want[tg.Name] {
			t.Errorf("%s container = %q, want %q", tg.Name, tg.Container, want[tg.Name])
		}
	}
}
