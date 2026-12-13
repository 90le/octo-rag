import type { Metadata } from "next";
import { productName, publisher } from "../../shared/header";
import { Header } from "./interactive";
import s from "./home.module.css";

export const metadata: Metadata = {
  title: `页面未找到 · ${productName}`,
};

export default function NotFound() {
  return <div className={s.site}>
    <Header />
    <main className={`${s.shell} ${s.hero}`}>
      <p className={s.eyebrow}>404 · {publisher} · {productName}</p>
      <div className={s.heroGrid}>
        <h1>页面未找到</h1>
        <div className={s.heroAside}>
          <p className={s.heroDescription}>请检查网址，或从首页和使用文档查找需要的内容。</p>
          <nav className={s.actions} aria-label="继续浏览">
            <a className={s.primary} href="/">返回首页</a>
            <a className={s.secondary} href="/docs/">查看文档</a>
          </nav>
        </div>
      </div>
    </main>
  </div>;
}
