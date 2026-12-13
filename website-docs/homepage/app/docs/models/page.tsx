import type { Metadata } from "next";
import { productName } from "../../../../shared/header";
import { ModelLeaderboard } from "../../model-leaderboard";

export const metadata: Metadata = {
  title: `${productName} · 上游模型评测参考`,
  description: "在相同数据以及配置参数下，横向对比 Chat、Embed 与 Rerank 的模型表现，并提供模型效果排行榜。",
};

export default function Page() {
  return <ModelLeaderboard />;
}
