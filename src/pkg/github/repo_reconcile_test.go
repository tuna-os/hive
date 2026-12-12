package github

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCheckRepo_Statuses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/tuna-os/hive":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name": "tuna-os/hive",
				"name":      "hive",
				"archived":  false,
			})
		case "/repos/tuna-os/wootc":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name": "tuna-os/wootc",
				"name":      "wootc",
				"archived":  true,
			})
		case "/repos/tuna-os/bootc-installer":
			http.Redirect(w, r, "/repos/tuna-os/installer", http.StatusMovedPermanently)
		case "/repos/tuna-os/installer":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name": "tuna-os/installer",
				"name":      "installer",
				"archived":  false,
			})
		case "/repos/tuna-os/old-archived":
			http.Redirect(w, r, "/repos/tuna-os/new-archived", http.StatusMovedPermanently)
		case "/repos/tuna-os/new-archived":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"full_name": "tuna-os/new-archived",
				"name":      "new-archived",
				"archived":  true,
			})
		case "/repos/tuna-os/PaperWM":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Not Found"})
		case "/repos/tuna-os/flaky":
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Internal Server Error"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := NewClientForTest(srv.URL, "tuna-os", []string{"hive"}, logger)
	ctx := context.Background()

	t.Run("active", func(t *testing.T) {
		res := client.CheckRepo(ctx, "hive")
		if res.Status != RepoStatusActive || res.Archived {
			t.Fatalf("got %+v, want active", res)
		}
	})

	t.Run("archived", func(t *testing.T) {
		res := client.CheckRepo(ctx, "wootc")
		if res.Status != RepoStatusArchived || !res.Archived {
			t.Fatalf("got %+v, want archived", res)
		}
	})

	t.Run("renamed via 301 redirect", func(t *testing.T) {
		res := client.CheckRepo(ctx, "bootc-installer")
		if res.Status != RepoStatusRenamed || res.RenamedTo != "tuna-os/installer" || res.Archived {
			t.Fatalf("got %+v, want renamed to tuna-os/installer", res)
		}
	})

	t.Run("renamed and archived", func(t *testing.T) {
		res := client.CheckRepo(ctx, "old-archived")
		if res.Status != RepoStatusRenamed || res.RenamedTo != "tuna-os/new-archived" || !res.Archived {
			t.Fatalf("got %+v, want renamed+archived", res)
		}
	})

	t.Run("not found 404", func(t *testing.T) {
		res := client.CheckRepo(ctx, "PaperWM")
		if res.Status != RepoStatusNotFound {
			t.Fatalf("got %+v, want not_found", res)
		}
	})

	t.Run("transient 500", func(t *testing.T) {
		res := client.CheckRepo(ctx, "flaky")
		if res.Status != RepoStatusError {
			t.Fatalf("got %+v, want error on 500", res)
		}
	})
}

func TestEnumerateActionable_RecordsNotFoundRepos(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/tuna-os/hive/issues", "/repos/tuna-os/hive/pulls":
			_ = json.NewEncoder(w).Encode([]any{})
		case "/repos/tuna-os/PaperWM/issues":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "Not Found"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := NewClientForTest(srv.URL, "tuna-os", []string{"hive", "PaperWM"}, logger)

	res, err := client.EnumerateActionable(context.Background())
	if err != nil {
		t.Fatalf("EnumerateActionable unexpected error: %v", err)
	}
	if len(res.NotFoundRepos) != 1 || res.NotFoundRepos[0] != "PaperWM" {
		t.Fatalf("NotFoundRepos = %v, want [PaperWM]", res.NotFoundRepos)
	}
}
