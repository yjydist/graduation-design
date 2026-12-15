package web

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"testing"

	"grad/internal/procurement"
)

func TestStateSharesProcurementCatalog(t *testing.T) {
	hub := NewHub()
	defer hub.Close()
	w := httptest.NewRecorder()
	testHandler(&demoConsole{}, hub).ServeHTTP(w, consoleRequest("GET", "/api/state", ""))
	var view struct {
		Catalog []procurement.CatalogItem `json:"catalog"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &view) != nil || !slices.Equal(view.Catalog, procurement.CatalogItems()) {
		t.Fatalf("catalog = %+v, status = %d", view.Catalog, w.Code)
	}
}
