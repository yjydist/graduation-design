package procurement

import (
	"slices"
	"testing"
)

func TestCatalogMatchesQuotationPrices(t *testing.T) {
	want := []CatalogItem{
		{ID: "P1", Name: "标准显示器", Resolution: "1920x1080", UnitPrice: 80000},
		{ID: "P2", Name: "专业显示器", Resolution: "3840x2160", UnitPrice: 120000},
	}
	if got := CatalogItems(); !slices.Equal(got, want) {
		t.Fatalf("catalog = %+v", got)
	}
	for _, item := range want {
		if price, ok := ProductPrice(item.ID); !ok || price != item.UnitPrice {
			t.Fatalf("%s price = %d, found = %v", item.ID, price, ok)
		}
	}
}
