import type { Metadata } from "next";
import "./globals.css";
import { brandAssets, productDescription, productName, publisher } from "../../shared/header";
import { themeInitializationScript } from "./theme";

export const metadata: Metadata = {
  title: `${productName} · ${publisher}企业知识问答与运营`,
  description: productDescription,
  // Reuse the documentation favicon so the homepage adds nothing at the site root.
  icons: { icon: brandAssets.favicon },
};

export default function RootLayout({
  children,
}: Readonly<{
  children: React.ReactNode;
}>) {
  return (
    <html lang="zh-CN" className="h-full antialiased" suppressHydrationWarning>
      <head><script dangerouslySetInnerHTML={{ __html: themeInitializationScript }} /></head>
      <body className="min-h-full flex flex-col">{children}</body>
    </html>
  );
}
