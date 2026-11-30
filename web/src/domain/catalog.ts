import { PRODUCT_CATALOG } from "@/api/contract.generated";
import { formatMinorAmount } from "@/lib/format";

export { PRODUCT_CATALOG };

/** Finds the published workbench product and its demo unit price. */
export function resolveCatalogProduct(productId: string) {
  return PRODUCT_CATALOG.find((product) => product.productId === productId);
}

export function resolveProductLabel(productId: string): string {
  const product = resolveCatalogProduct(productId);
  return product
    ? `${product.name} (${formatMinorAmount(product.unitPriceMinor, product.currency)})`
    : productId;
}
