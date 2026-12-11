package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 进件材料上传接口放宽到 uploadBodyBytes，其余接口仍为 maxBodyBytes。
func TestBodyLimitPerPath(t *testing.T) {
	read := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	h := bodyLimit()(read)
	body := bytes.Repeat([]byte("x"), 3<<20) // 3MB：超过全局上限、低于上传上限
	cases := []struct {
		method, path string
		want         int
	}{
		{http.MethodPost, "/merchant/api/applyments/upload", http.StatusOK},
		{http.MethodPost, "/admin/api/applyments/upload", http.StatusOK},
		{http.MethodPost, "/merchant/api/applyments", http.StatusRequestEntityTooLarge},
		{http.MethodPut, "/merchant/api/applyments/upload", http.StatusRequestEntityTooLarge},
		{http.MethodPost, "/api/pay/create", http.StatusRequestEntityTooLarge},
	}
	for _, tc := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, bytes.NewReader(body)))
		if rec.Code != tc.want {
			t.Errorf("%s %s：期望 %d，得到 %d", tc.method, tc.path, tc.want, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/merchant/api/applyments/upload", bytes.NewReader(make([]byte, uploadBodyBytes+1))))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("超过上传上限应拒绝，得到 %d", rec.Code)
	}
}
