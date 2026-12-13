#!/usr/bin/env python3
"""Validate Octo release notes, or add one topic without modifying a release."""
from __future__ import annotations

import argparse
from datetime import date
from difflib import unified_diff
from pathlib import Path
import re
import sys

ROOT = Path(__file__).resolve().parents[1]
PENDING = "[未发布]"
GROUPS = ("新增", "改进", "修复")
RELEASE = re.compile(r"\[((?:0|[1-9]\d*)(?:\.(?:0|[1-9]\d*)){2})\] - (\d{4}-\d{2}-\d{2})")
ITEM = re.compile(r"- \*\*([^\n*]+)\*\*\s+(\S.*)")
BATCH = re.compile(r"第[零一二三四五六七八九十百千万两〇\d]+批|^批次\s*\d", re.I)


def lines(text):
    """Ignore examples in fenced code, including headings inside examples."""
    fence = ""
    for number, line in enumerate(text.splitlines(), 1):
        if fence:
            if line.strip().startswith(fence) and not line.strip().strip(fence[0]):
                fence = ""
        elif marker := re.match(r"^ {0,3}(\x60{3,}|~{3,})", line):
            fence = marker[1]
        elif line.strip():
            yield number, line.strip()


def validate(text, version):
    """Return (line, reason) diagnostics. Release ordering uses numeric parts."""
    problems = []
    sections = []
    topics = set()
    versions = []
    last_date = None
    current = None
    section = None
    first_version = None
    pending_seen = False
    for line_no, line in lines(text):
        if header := re.fullmatch(r"(#{1,6})\s+(.+?)(?:\s+#+)?", line):
            level, title = len(header[1]), header[2].strip()
            if level == 1 and current is None and title == "Changelog":
                continue
            if level == 2:
                sections, section, topics = [], None, set()
                if title == PENDING:
                    if current is not None:
                        problems.append((line_no, "「未发布」只能出现一次，且须位于首个版本之前"))
                    pending_seen = True
                elif match := RELEASE.fullmatch(title):
                    number = tuple(map(int, match[1].split(".")))
                    if first_version is None:
                        first_version = match[1]
                        if first_version != version:
                            problems.append((line_no, f"最新版本 {first_version} 与 VERSION {version} 不一致"))
                    if versions and number >= versions[-1]:
                        problems.append((line_no, "版本须唯一并从新到旧排列"))
                    versions.append(number)
                    try:
                        released = date.fromisoformat(match[2])
                    except ValueError:
                        problems.append((line_no, "发布日期无效"))
                    else:
                        if last_date is not None and released > last_date:
                            problems.append((line_no, "发布日期须从新到旧排列"))
                        last_date = released
                else:
                    problems.append((line_no, "版本标题应为 ## [未发布] 或 ## [x.y.z] - YYYY-MM-DD"))
                current = title
            elif level == 3 and current and title in GROUPS:
                if title in sections:
                    problems.append((line_no, f"同一版本内「{title}」重复，请合并到已有分类"))
                elif sections and GROUPS.index(title) < GROUPS.index(sections[-1]):
                    problems.append((line_no, "分类顺序应为新增、改进、修复，无条目可省略"))
                sections.append(title)
                section, topics = title, set()
            else:
                problems.append((line_no, "每版只按新增、改进、修复分类，移植批次留在 PR 中"))
            continue
        if not re.match(r"^[-*+]\s|^\d+[.)]\s", line):
            continue
        item = ITEM.fullmatch(line)
        if not section or not item or not item[1].strip():
            problems.append((line_no, "条目应写在分类下，格式为「- **主题**　用户可感知的变化」"))
            continue
        key = re.sub(r"\s+", "", item[1]).casefold()
        if key in topics:
            problems.append((line_no, f"「{item[1]}」重复，请合并同类项"))
        if BATCH.search(key):
            problems.append((line_no, "主题请使用功能名，不要使用移植批次"))
        topics.add(key)
    if not pending_seen:
        problems.append((1, "请在正式版本前保留 ## [未发布]"))
    if not first_version:
        problems.append((1, f"缺少已发布的版本 {version}"))
    return problems


def add_topic(text, version, category, topic, message, pr=None):
    """Only insert into the pending block. Never overwrite an existing topic."""
    if problems := validate(text, version):
        raise ValueError(f"第 {problems[0][0]} 行：{problems[0][1]}")
    if category not in GROUPS or not topic.strip() or not message.strip():
        raise ValueError("请选择分类并提供主题和说明")
    if len((topic + message).splitlines()) != 1 or any(c in topic + message for c in "\r\n"):
        raise ValueError("每条变更限一行")
    if pr is not None and pr <= 0:
        raise ValueError("PR 号应为正整数")
    record = f"- **{topic.strip()}**　{message.strip()}"
    if pr:
        record += f" [#{pr}](https://github.com/90le/octo-weknora/pull/{pr})"
    rows = text.splitlines(keepends=True)
    found, pending = False, False
    for no, line in lines(text):
        if re.fullmatch(r"##\s+\[未发布\](?:\s+#+)?", line):
            pending = True
        elif pending and re.match(r"^##\s", line):
            break
        elif pending and (header := re.fullmatch(r"###\s+(\S+)(?:\s+#+)?", line)):
            if GROUPS.index(header[1]) > GROUPS.index(category):
                break
            found = header[1] == category
        elif found and line == record:
            return text
    else:
        raise ValueError("缺少已发布版本分界")
    index = no - 1
    while index and not rows[index - 1].strip():
        index -= 1
    newline = "\r\n" if "\r\n" in text else "\n"
    addition = [record] if found else ["", f"### {category}", "", record]
    if index == no - 1:
        addition.append("")
    rows.insert(index, newline.join(addition) + newline)
    candidate = "".join(rows)
    if problems := validate(candidate, version):
        raise ValueError(problems[0][1])
    return candidate


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("category", choices=GROUPS)
    parser.add_argument("topic", help="功能名，已有同名条目时直接编辑原条目")
    parser.add_argument("message", help="用户可感知的变化")
    parser.add_argument("--pr", type=int)
    parser.add_argument("--write", action="store_true", help="写入未发布区，默认仅显示差异")
    args = parser.parse_args()
    path = ROOT / "CHANGELOG.md"
    original = path.read_bytes().decode("utf-8")
    version = (ROOT / "VERSION").read_text(encoding="utf-8").strip().lstrip("v")
    try:
        updated = add_topic(original, version, args.category, args.topic, args.message, args.pr)
    except ValueError as error:
        parser.error(str(error))
    if updated == original:
        print("已有相同条目，无需修改。")
    elif args.write:
        path.write_bytes(updated.encode("utf-8"))
    else:
        sys.stdout.writelines(unified_diff(original.splitlines(True), updated.splitlines(True),
                                           fromfile="a/CHANGELOG.md", tofile="b/CHANGELOG.md"))


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8")
    main()
