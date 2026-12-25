#!/usr/bin/env python3
"""校验与更新 Octo CHANGELOG.md 未发布条目。"""
from __future__ import annotations
import argparse, os, re, stat, sys, tempfile
from datetime import date
from difflib import unified_diff
from pathlib import Path
ROOT = Path(__file__).resolve().parents[1]
PENDING, GROUPS = "[未发布]", ("新增", "改进", "修复")
RELEASE = re.compile(r"\[((?:0|[1-9]\d*)(?:\.(?:0|[1-9]\d*)){2})\] - (\d{4}-\d{2}-\d{2})")
ITEM = re.compile(r"- \*\*([^\n*]+)\*\*\s+(\S.*)")

def lines(text):
    fence = ""
    for n, raw in enumerate(text.splitlines(), 1):
        s = raw.strip()
        if fence:
            if s.startswith(fence) and not s.strip(fence[0]): fence = ""
        elif m := re.match(r"^ {0,3}(`{3,}|~{3,})", raw): fence = m[1]
        elif s: yield n, s


def validate(text, version):
    problems, sections, topics, versions, last_date, current, section, first, pending = [], [], set(), [], None, None, None, None, False
    for ln, line in lines(text):
        if re.match(r"(?:<{7,}|={7,}|>{7,}|\|{7,})(?:\s|$)", line): problems.append((ln, "日志包含未处理的 Git 冲突标记"))
        elif h := re.fullmatch(r"(#{1,6})\s+(.+?)(?:\s+#+)?", line):
            lvl, title = len(h[1]), h[2].strip()
            if lvl == 1 and current is None and title == "Changelog": continue
            if lvl == 2:
                sections, section, topics, current = [], None, set(), title
                if title == PENDING:
                    if pending or versions: problems.append((ln, "「未发布」只能出现一次，且须位于首个版本之前"))
                    pending = True
                elif m := RELEASE.fullmatch(title):
                    num = tuple(map(int, m[1].split(".")))
                    if first is None and (first := m[1]) != version: problems.append((ln, f"最新版本 {first} 与 VERSION {version} 不一致"))
                    if versions and num >= versions[-1]: problems.append((ln, "版本须唯一并从新到旧排列"))
                    versions.append(num)
                    try:
                        if last_date is not None and (d := date.fromisoformat(m[2])) > last_date: problems.append((ln, "发布日期须从新到旧排列"))
                        last_date = date.fromisoformat(m[2])
                    except ValueError: problems.append((ln, "发布日期无效"))
                else: problems.append((ln, "版本标题应为 ## [未发布] 或 ## [x.y.z] - YYYY-MM-DD"))
            elif lvl == 3 and current and title in GROUPS:
                if title in sections or (sections and GROUPS.index(title) < GROUPS.index(sections[-1])): problems.append((ln, f"分类「{title}」重复或顺序错误"))
                sections.append(title); section = title
                if current != PENDING: topics.clear()
            else: problems.append((ln, "每版只按新增、改进、修复分类"))
        elif re.match(r"^[-*+]\s|^\d+[.)]\s", line):
            if not section or not (item := ITEM.fullmatch(line)) or not item[1].strip(): problems.append((ln, "条目应写在分类下，格式为「- **主题**　用户可感知的变化」"))
            elif (key := re.sub(r"\s+", "", item[1]).casefold()) in topics: problems.append((ln, f"「{item[1]}」重复，请合并同类项"))
            else: topics.add(key)
    return problems + ([] if pending else [(1, "请在正式版本前保留 ## [未发布]")]) + ([] if first else [(1, f"缺少已发布的版本 {version}")])

def published_changes(before, after):
    hist = lambda t: [(n, s) for n, s in lines(t) if re.fullmatch(r"##\s+\[\d+\.\d+\.\d+\]\s+-\s+\d{4}-\d{2}-\d{2}(?:\s+#+)?", s)]
    old, new = hist(before), hist(after)
    if not old: return [(1, "基线缺少可核对的已发布记录")]
    if (extra := len(new) - len(old)) not in (0, 1): return [(1, "不得删除历史版本或一次插入多个发布版本")]
    return [] if before.splitlines()[old[0][0] - 1:] == after.splitlines()[(line := new[extra][0]) - 1:] else [(line, "已发布版本与基线不同，请将变化写入「未发布」")]

def add_topic(text, version, category, topic, message, pr=None):
    if problems := validate(text, version): raise ValueError(f"第 {problems[0][0]} 行：{problems[0][1]}")
    if category not in GROUPS or not topic.strip() or not message.strip() or "\n" in topic + message or "\r" in topic + message or (pr is not None and pr <= 0):
        raise ValueError("参数无效：请提供有效分类、单行主题/说明及正整数 PR")
    record = f"- **{topic.strip()}**　{message.strip()}" + (f" [#{pr}](https://github.com/90le/octo-rag/pull/{pr})" if pr else "")
    rows, found, pending = text.splitlines(keepends=True), False, False
    for no, line in lines(text):
        if re.fullmatch(r"##\s+\[未发布\](?:\s+#+)?", line): pending = True
        elif pending and re.match(r"^##\s", line): break
        elif pending and (h := re.fullmatch(r"###\s+(\S+)(?:\s+#+)?", line)):
            if GROUPS.index(h[1]) > GROUPS.index(category): break
            found = h[1] == category
        elif found and line == record: return text
    else: raise ValueError("缺少已发布版本分界")
    idx = no - 1
    while idx and not rows[idx - 1].strip(): idx -= 1
    nl = "\r\n" if "\r\n" in text else "\n"
    rows.insert(idx, nl.join(([record] if found else ["", f"### {category}", "", record]) + ([""] if idx == no - 1 else [])) + nl)
    if problems := validate(candidate := "".join(rows), version): raise ValueError(problems[0][1])
    return candidate

def main():
    p = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    p.add_argument("category", choices=GROUPS); p.add_argument("topic"); p.add_argument("message"); p.add_argument("--pr", type=int); p.add_argument("--write", action="store_true")
    args = p.parse_args(); path = ROOT / "CHANGELOG.md"
    try:
        if not stat.S_ISREG((info := path.lstat()).st_mode): raise ValueError("CHANGELOG.md 必须是普通文件")
        orig = path.read_bytes().decode("utf-8")
        upd = add_topic(orig, (ROOT / "VERSION").read_text(encoding="utf-8").strip().lstrip("v"), args.category, args.topic, args.message, args.pr)
        if upd == orig: print("已有相同条目，无需修改。")
        elif args.write:
            fd, name = tempfile.mkstemp(dir=path.parent, prefix=".CHANGELOG."); os.close(fd); tmp = Path(name)
            try: tmp.write_bytes(upd.encode("utf-8")); tmp.chmod(stat.S_IMODE(info.st_mode)); os.replace(tmp, path)
            finally: tmp.unlink(missing_ok=True)
        else: sys.stdout.writelines(unified_diff(orig.splitlines(True), upd.splitlines(True), "a/CHANGELOG.md", "b/CHANGELOG.md"))
    except (OSError, ValueError) as err: p.error(str(err))
if __name__ == "__main__": sys.stdout.reconfigure(encoding="utf-8"); main()
