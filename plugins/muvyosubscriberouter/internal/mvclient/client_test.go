package mvclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMuvyoClientV4Endpoints(t *testing.T) {
	var gotOrganizeCopyNonMedia any
	var gotStrmOrganize any
	var cloudBrowseFallbackHit bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != "secret_mv_key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/system/health":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/api/v1/resource-search/search":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if _, hasChannels := body["channels"]; hasChannels {
				t.Errorf("expected engines to take precedence over channels")
			}
			_, _ = w.Write([]byte(`{"success":true,"data":{"items":[{"title":"Test Show S01","share_url":"https://115.com/s/sw123456","share_code":"ab12"}],"engine_details":[{"engine":"pansou","count":1}]}}`))
		case "/api/v1/share-transfer/parse":
			_, _ = w.Write([]byte(`{"success":true,"data":{"share_code":"sw123456","receive_code":""}}`))
		case "/api/v1/files/cloud/browse":
			w.WriteHeader(http.StatusNotFound)
		case "/api/v1/files/115/browse":
			cloudBrowseFallbackHit = true
			_, _ = w.Write([]byte(`{"success":true,"data":{"items":[{"name":"ep01.mkv","fid":"f1","pc":"pc1"}]}}`))
		case "/api/v1/organize/transfer":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotOrganizeCopyNonMedia = body["copy_non_media"]
			_, _ = w.Write([]byte(`{"success":true,"data":{"success":1,"failed":0,"skipped":0,"items":[{"status":"moved","new_path":"/已整理/series/TestShow/Season 1/ep01.mkv","strm_path":"/strm/series/TestShow/Season 1/ep01.strm"}]}}`))
		case "/api/v1/strm/generate":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotStrmOrganize = body["organize"]
			_, _ = w.Write([]byte(`{"success":true,"data":{"generated":1}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := New(Options{BaseURL: srv.URL, APIKey: "secret_mv_key", AuthScheme: "x-api-key"})
	if err != nil {
		t.Fatalf("New error: %v", err)
	}

	ctx := context.Background()
	if hc := c.HealthCheck(ctx); !hc.OK {
		t.Fatalf("HealthCheck failed: %+v", hc)
	}

	sr, err := c.SearchResources(ctx, "Test Show", []string{"old_ch"}, []string{"pansou"})
	if err != nil || !sr.OK || len(sr.Items) != 1 {
		t.Fatalf("SearchResources failed: %+v err=%v", sr, err)
	}

	pr, err := c.ParseShare(ctx, "https://115.com/s/sw123456", "")
	if err != nil || !pr.OK || pr.ShareCode != "sw123456" {
		t.Fatalf("ParseShare failed: %+v err=%v", pr, err)
	}

	br, err := c.BrowseCloudFolder(ctx, "cid1", "", 100)
	if err != nil || !br.OK || !cloudBrowseFallbackHit || len(br.Items) != 1 {
		t.Fatalf("BrowseCloudFolder fallback failed: %+v err=%v fallback=%v", br, err, cloudBrowseFallbackHit)
	}

	or, err := c.OrganizeTransfer(ctx, OrganizeRequest{
		Files:         []OrganizeFile{{Name: "ep01.mkv", SourcePath: "/mv_staging/a/ep01.mkv", SourceFileID: "f1", IsCloudSource: true}},
		TargetDir:     "/已整理",
		StrmDir:       "/strm",
		TMDBID:        1396,
		IsCloudTarget: true,
	})
	if err != nil || !or.OK {
		t.Fatalf("OrganizeTransfer failed: %+v err=%v", or, err)
	}
	if gotOrganizeCopyNonMedia != false {
		t.Errorf("copy_non_media = %v, want false", gotOrganizeCopyNonMedia)
	}
	if len(or.ResolvedStrmDirs) != 1 || or.ResolvedStrmDirs[0] != "/strm/series/TestShow/Season 1" {
		t.Errorf("ResolvedStrmDirs = %v", or.ResolvedStrmDirs)
	}

	gr, err := c.GenerateStrm(ctx, GenerateStrmRequest{SourceDir: "/已整理/series/TestShow/Season 1", TargetDir: "/strm", Cloud: true})
	if err != nil || !gr.OK {
		t.Fatalf("GenerateStrm failed: %+v err=%v", gr, err)
	}
	if gotStrmOrganize != false {
		t.Errorf("strm generate organize = %v, want false", gotStrmOrganize)
	}
}
