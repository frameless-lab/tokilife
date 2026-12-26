package studio

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

// TestStudioRefPackDownloadConcurrentShutdown verifies P0-02:
// handleRefPackDownload must guard jobsWG.Add(1) with jobsMu + closed check so
// racing with Shutdown() never panics with "sync: WaitGroup misuse" and post-
// shutdown calls cleanly return 503 Service Unavailable.
func TestStudioRefPackDownloadConcurrentShutdown(t *testing.T) {
	// Stub download endpoint that blocks briefly or fails fast without external network.
	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer dlSrv.Close()

	for iter := 0; iter < 10; iter++ {
		srv, err := New(Options{
			DefaultWorkDir: t.TempDir(),
			HTTPClient:     dlSrv.Client(),
		})
		if err != nil {
			t.Fatalf("studio.New: %v", err)
		}

		body := []byte(`{"url":"` + dlSrv.URL + `/pack.zip"}`)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				req := httptest.NewRequest(http.MethodPost, "/api/studio/refpack/download", bytes.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				rr := httptest.NewRecorder()
				srv.handleRefPackDownload(rr, req)
				if rr.Code != http.StatusAccepted && rr.Code != http.StatusOK && rr.Code != http.StatusServiceUnavailable {
					t.Errorf("unexpected status during concurrent shutdown: %d body=%s", rr.Code, rr.Body.String())
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			srv.Shutdown()
		}()
		close(start)
		wg.Wait()

		// Post-shutdown download request must return 503 without panicking.
		req := httptest.NewRequest(http.MethodPost, "/api/studio/refpack/download", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rr := httptest.NewRecorder()
		srv.handleRefPackDownload(rr, req)
		if rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("post-shutdown status = %d, want 503 (body=%s)", rr.Code, rr.Body.String())
		}
	}
}
