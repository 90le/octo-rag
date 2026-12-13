import Image from "next/image";
import { brandAssets, productName } from "../../shared/header";

export function BrandLogo({ priority = false }: { priority?: boolean }) {
  return (
    <span className="wk-logo">
      <Image className="wk-logo-light" src={brandAssets.light} alt={productName} width={285} height={108} priority={priority} />
      <Image className="wk-logo-dark" src={brandAssets.dark} alt={productName} width={285} height={108} priority={priority} />
    </span>
  );
}
