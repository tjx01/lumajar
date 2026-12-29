package e2e

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/color"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestResumableUploadsOpenAPIContract(t *testing.T) {
	env := NewTestEnv(t, TestEnvOptions{})
	env.SeedUser("upload-contract@example.com", "Upload User", "Pass1234!", true)
	ios := env.NewIOSClient()
	if _, err := ios.Login("upload-contract@example.com", "Pass1234!"); err != nil {
		t.Fatalf("login: %v", err)
	}

	doAndValidate := func(method, path string, body []byte, headers map[string]string, wantStatus int) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, env.BaseURL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		respBody, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != wantStatus {
			t.Fatalf("%s %s: want status %d, got %d (body=%s)", method, path, wantStatus, resp.StatusCode, string(respBody))
		}
		if err := env.Validator.ValidateResponse(method, path, resp.StatusCode, resp.Header.Get("Content-Type"), respBody); err != nil {
			t.Fatalf("OpenAPI validation failed for %s %s: %v (body=%s)", method, path, err, string(respBody))
		}
		resp.Body = io.NopCloser(bytes.NewReader(respBody))
		return resp
	}

	// 1. OPTIONS /api/uploads (public)
	optResp := doAndValidate(http.MethodOptions, "/api/uploads", nil, nil, http.StatusOK)
	if optResp.Header.Get("Accept-Patch") != "application/partial-upload" || optResp.Header.Get("Upload-Limit") == "" {
		t.Fatalf("unexpected OPTIONS headers: %v", optResp.Header)
	}

	// 2. Single-shot POST /api/uploads
	img1 := MakeJPEG(t, 120, 90, color.RGBA{R: 20, G: 100, B: 200, A: 255})
	sum1 := sha1.Sum(img1)
	authHdr := "Bearer " + ios.AccessToken
	post1 := doAndValidate(http.MethodPost, "/api/uploads", img1, map[string]string{
		"Authorization":       authHdr,
		"Content-Type":        "application/octet-stream",
		"Repr-Digest":         "sha=:" + base64.StdEncoding.EncodeToString(sum1[:]) + ":",
		"Upload-Length":       fmt.Sprintf("%d", len(img1)),
		"X-Immich-Asset-Data": `original-file-name="single.jpg", file-created-at="2026-12-20T08:00:00Z", file-modified-at="2026-12-20T08:00:00Z"`,
	}, http.StatusOK)
	if post1.Header.Get("Upload-Complete") != "?1" || post1.Header.Get("Upload-Limit") == "" {
		t.Fatalf("unexpected single-shot POST headers: %v", post1.Header)
	}

	// 3. Multi-chunk POST (201) -> GET (204) -> PUT sidecar (204) -> PATCH partial (204) -> PATCH final (200)
	img2 := MakeJPEG(t, 140, 100, color.RGBA{R: 180, G: 60, B: 40, A: 255})
	sum2 := sha1.Sum(img2)
	c1, c2 := len(img2)/3, (2*len(img2))/3

	post2 := doAndValidate(http.MethodPost, "/api/uploads", img2[:c1], map[string]string{
		"Authorization":       authHdr,
		"Content-Type":        "application/octet-stream",
		"Repr-Digest":         "sha=:" + base64.StdEncoding.EncodeToString(sum2[:]) + ":",
		"Upload-Complete":     "?0",
		"Upload-Length":       fmt.Sprintf("%d", len(img2)),
		"X-Immich-Asset-Data": `original-file-name="chunked.jpg", file-created-at="2026-12-21T08:00:00Z", file-modified-at="2026-12-21T08:00:00Z"`,
	}, http.StatusCreated)
	loc := post2.Header.Get("Location")
	if !strings.HasPrefix(loc, "/api/uploads/") || post2.Header.Get("Upload-Complete") != "?0" {
		t.Fatalf("unexpected chunked POST headers: %v", post2.Header)
	}

	getResp := doAndValidate(http.MethodGet, loc, nil, map[string]string{"Authorization": authHdr}, http.StatusNoContent)
	if getResp.Header.Get("Upload-Offset") != fmt.Sprintf("%d", c1) || getResp.Header.Get("Upload-Complete") != "?0" {
		t.Fatalf("unexpected GET headers: %v", getResp.Header)
	}

	doAndValidate(http.MethodPut, loc+"/sidecar", []byte("<x:xmpmeta/>"), map[string]string{
		"Authorization": authHdr,
		"Content-Type":  "application/xml",
	}, http.StatusNoContent)

	patch1 := doAndValidate(http.MethodPatch, loc, img2[c1:c2], map[string]string{
		"Authorization":   authHdr,
		"Content-Type":    "application/partial-upload",
		"Upload-Offset":   fmt.Sprintf("%d", c1),
		"Upload-Complete": "?0",
	}, http.StatusNoContent)
	if patch1.Header.Get("Upload-Offset") != fmt.Sprintf("%d", c2) || patch1.Header.Get("Upload-Complete") != "?0" {
		t.Fatalf("unexpected PATCH partial headers: %v", patch1.Header)
	}

	patch2 := doAndValidate(http.MethodPatch, loc, img2[c2:], map[string]string{
		"Authorization":   authHdr,
		"Content-Type":    "application/partial-upload",
		"Upload-Offset":   fmt.Sprintf("%d", c2),
		"Upload-Complete": "?1",
	}, http.StatusOK)
	if patch2.Header.Get("Upload-Complete") != "?1" {
		t.Fatalf("unexpected PATCH final headers: %v", patch2.Header)
	}
	var mediaResp struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.NewDecoder(patch2.Body).Decode(&mediaResp); err != nil {
		t.Fatal(err)
	}
	if mediaResp.ID == "" || mediaResp.Status != "created" {
		t.Fatalf("unexpected AssetMediaResponseDto: %+v", mediaResp)
	}

	// 4. DELETE /api/uploads/{id}
	img3 := MakeJPEG(t, 100, 100, color.RGBA{R: 10, G: 200, B: 10, A: 255})
	sum3 := sha1.Sum(img3)
	post3 := doAndValidate(http.MethodPost, "/api/uploads", img3[:16], map[string]string{
		"Authorization":       authHdr,
		"Content-Type":        "application/octet-stream",
		"Repr-Digest":         "sha=:" + base64.StdEncoding.EncodeToString(sum3[:]) + ":",
		"Upload-Complete":     "?0",
		"X-Immich-Asset-Data": `original-file-name="cancel.jpg", file-created-at="2026-12-21T08:00:00Z", file-modified-at="2026-12-21T08:00:00Z"`,
	}, http.StatusCreated)
	doAndValidate(http.MethodDelete, post3.Header.Get("Location"), nil, map[string]string{"Authorization": authHdr}, http.StatusNoContent)
}
