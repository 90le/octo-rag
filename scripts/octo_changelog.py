#!/usr/bin/env python3
"""维护 Octo 未发布条目，预览或合并仅含新增主题的 Git 冲突。"""
from __future__ import annotations

import argparse
from datetime import date
from difflib import unified_diff
from graphlib import CycleError, TopologicalSorter
import heapq
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
import tempfile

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


def _topic_key(topic):
    return re.sub(r"\s+", "", topic).casefold()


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
        if re.match(r"(?:<{7,}|={7,}|>{7,}|\|{7,})(?:\s|$)", line):
            problems.append((line_no, "日志包含未处理的 Git 冲突标记"))
            continue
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
                section = title
                # Existing releases can contain a feature under several headings.
                # Enforce one entry per feature across the entire pending release.
                if current != PENDING:
                    topics.clear()
            else:
                problems.append((line_no, "每版只按新增、改进、修复分类，移植批次留在 PR 中"))
            continue
        if not re.match(r"^[-*+]\s|^\d+[.)]\s", line):
            continue
        item = ITEM.fullmatch(line)
        if not section or not item or not item[1].strip():
            problems.append((line_no, "条目应写在分类下，格式为「- **主题**　用户可感知的变化」"))
            continue
        key = _topic_key(item[1])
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


def published_changes(before, after):
    """Allow one new release ahead of the baseline. Freeze the rest, ignoring CRLF."""
    def history(text):
        return [(n, line) for n, line in lines(text)
                if re.fullmatch(r"##\s+\[\d+\.\d+\.\d+\]\s+-\s+\d{4}-\d{2}-\d{2}(?:\s+#+)?", line)]

    old, new = history(before), history(after)
    if not old:
        return [(1, "基线缺少可核对的已发布记录")]
    extra = len(new) - len(old)
    if extra not in (0, 1):
        return [(1, "不得删除历史版本或一次插入多个发布版本")]
    line = new[extra][0]
    if before.splitlines()[old[0][0]-1:] != after.splitlines()[line-1:]:
        return [(line, "已发布版本与基线不同，请将本次变化写入「未发布」，保留原版本事实")]
    return []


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


def _parse_pending(text, version):
    """Require an unambiguous one-line list, preserving the surrounding text verbatim."""
    if problems := validate(text, version):
        raise ValueError(f"第 {problems[0][0]} 行：{problems[0][1]}")
    eol = "\r\n" if "\r\n" in text else "\n"
    if re.search(r"[\r\n\x00]", text.replace(eol, "")):
        raise ValueError("日志含有混合换行或二进制内容")
    rows = text.splitlines(keepends=True)
    start, end = [n - 1 for n, line in lines(text) if re.match(r"##\s", line)][:2]
    if rows[start] != f"## {PENDING}{eol}" or not rows[end].startswith(f"## [{version}] - "):
        raise ValueError("无法确认未发布区的边界")
    first = next((i for i in range(start + 1, end) if rows[i].lstrip().startswith("###")), end)
    if rows[start + 1] != eol or rows[first - 1] != eol:
        raise ValueError("未发布区的标题和正文须用空行分隔")

    groups = {group: {} for group in GROUPS}
    i = first
    while i < end:
        group = rows[i].removesuffix(eol).removeprefix("### ")
        if group not in groups or rows[i] != f"### {group}{eol}" or rows[i + 1] != eol:
            raise ValueError(f"第 {i + 1} 行不是规范的分类标题")
        i += 2
        while i < end and rows[i] != eol:
            row = rows[i].removesuffix(eol)
            match = ITEM.fullmatch(row)
            if not match or row != row.strip() or match[1] != match[1].strip() or "\t" in row:
                raise ValueError(f"第 {i + 1} 行无法作为单行主题合并")
            groups[group][_topic_key(match[1])] = row
            i += 1
        if not groups[group] or i >= end:
            raise ValueError("分类须包含条目，并与下一段空一行")
        i += 1
    return "".join(rows[:first]), groups, "".join(rows[end:]), eol


def _merge_group(group, base, ours, theirs):
    """Keep both branches' relative order. A tie is independent of merge direction."""
    graph = TopologicalSorter()
    for side in (ours, theirs):
        if [(key, row) for key, row in side.items() if key in base] != list(base.items()):
            raise ValueError(f"「{group}」已有条目被删除、改写或重排，请手工合并")
        previous = ()
        for key in side:
            graph.add(key, *previous)
            previous = (key,)
    for key in ours.keys() & theirs.keys():
        if ours[key] != theirs[key]:
            raise ValueError(f"「{group}」的同名主题「{key}」内容不同，请手工合并")
    try:
        graph.prepare()
    except CycleError as error:
        raise ValueError(f"「{group}」的条目顺序互相冲突，请手工合并") from error
    # Reconsider newly available topics after every item. Merging independent
    # PRs in a different order then yields the same sequence.
    rows = ours | theirs
    ready = []
    while graph.is_active():
        for key in graph.get_ready():
            heapq.heappush(ready, key)
        key = heapq.heappop(ready)
        yield rows[key]
        graph.done(key)


def merge_unreleased(base, ours, theirs, version):
    """Only merge insertions into the unreleased groups, never rewrite published notes."""
    before, original, after, eol = _parse_pending(base, version)
    sides = []
    new_topics = {}
    for text in (ours, theirs):
        header, groups, history, newline = _parse_pending(text, version)
        if (header, history, newline) != (before, after, eol):
            raise ValueError("版本导航、原有正文或已发布记录发生变化，请手工合并")
        additions = [(group, key) for group in GROUPS for key in groups[group] if key not in original[group]]
        if not additions:
            raise ValueError("仅支持双方都在未发布区新增主题的冲突")
        for group, key in additions:
            if new_topics.setdefault(key, group) != group:
                raise ValueError(f"新增主题「{key}」的归类不一致，请手工合并")
        sides.append(groups)

    parts = [before]
    for group in GROUPS:
        rows = list(_merge_group(group, original[group], sides[0][group], sides[1][group]))
        if rows:
            parts.append(eol.join([f"### {group}", "", *rows, "", ""]))
    result = "".join(parts) + after
    if problems := validate(result, version):
        raise ValueError(problems[0][1])
    return result


def _git(*args):
    command = subprocess.run(["git", *args], cwd=ROOT, capture_output=True)
    if command.returncode:
        raise ValueError("无法读取 Git 冲突或 AUTO_MERGE 快照，请手工合并")
    return command.stdout


def _conflict_state():
    # Pin the three blobs, so another Git operation cannot mix stages between reads.
    entries = _git("ls-files", "--unmerged", "--", "CHANGELOG.md").splitlines()
    fields = [entry.split() for entry in entries]
    if len(fields) != 3 or any(
        len(row) != 4 or row[0] != b"100644" or row[2:] != [stage, b"CHANGELOG.md"]
        for row, stage in zip(fields, (b"1", b"2", b"3"))
    ):
        raise ValueError("CHANGELOG.md 没有可核对的普通文件三方冲突")
    snapshot = _git("rev-parse", "--verify", "AUTO_MERGE:CHANGELOG.md").strip().decode("ascii")
    return tuple(row[1].decode("ascii") for row in fields), snapshot


def _resolve(original, version, state):
    stages, snapshot = state
    # AUTO_MERGE records the exact conflict generated by Git's ort strategy.
    # Compare the checked-out representation too, including Git's CRLF conversion.
    conflict = _git("cat-file", "blob", snapshot).decode("utf-8")
    expected = _git("cat-file", "--filters", "--path=CHANGELOG.md", snapshot).decode("utf-8")
    if not re.search(r"(?m)^<{7,} ", conflict) or original != expected:
        raise ValueError("冲突文件已被手工修改或缺少冲突标记，未写入")
    blobs = [_git("cat-file", "blob", oid).decode("utf-8") for oid in stages]
    merged = merge_unreleased(*blobs, version)
    if original == conflict:
        return merged
    if "\r" not in conflict and original == conflict.replace("\n", "\r\n"):
        return merged.replace("\n", "\r\n")
    raise ValueError("工作区文件转换不明确，请手工合并")


def _atomic_write(path, original, updated, state):
    info = path.lstat()
    stream = tempfile.NamedTemporaryFile(dir=path.parent, prefix=".CHANGELOG.", delete=False)
    temporary = Path(stream.name)
    try:
        with stream:
            stream.write(updated.encode("utf-8"))
            stream.flush()
            os.fsync(stream.fileno())
        temporary.chmod(stat.S_IMODE(info.st_mode))
        if state and _conflict_state() != state:
            raise ValueError("Git 冲突已经变化，请重新预览")
        current = path.lstat()
        if not stat.S_ISREG(current.st_mode) or not os.path.samestat(current, info):
            raise ValueError("CHANGELOG.md 已被替换，未写入")
        if path.read_bytes() != original.encode("utf-8"):
            raise ValueError("CHANGELOG.md 已经变化，未写入")
        os.replace(temporary, path)
    finally:
        temporary.unlink(missing_ok=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("category", choices=(*GROUPS, "resolve"), help="新增条目的分类，或用 resolve 合并 Git 冲突")
    parser.add_argument("topic", nargs="?", help="功能名，已有同名条目时直接编辑原条目")
    parser.add_argument("message", nargs="?", help="用户可感知的变化")
    parser.add_argument("--pr", type=int)
    parser.add_argument("--write", action="store_true", help="写入未发布区，默认仅显示差异")
    args = parser.parse_args()
    path = ROOT / "CHANGELOG.md"
    try:
        if not stat.S_ISREG(path.lstat().st_mode):
            raise ValueError("CHANGELOG.md 必须是普通文件")
        original = path.read_bytes().decode("utf-8")
        version = (ROOT / "VERSION").read_text(encoding="utf-8").strip().lstrip("v")
        state = None
        if args.category == "resolve":
            if args.topic is not None or args.message is not None or args.pr is not None:
                parser.error("resolve 只接受 --write")
            state = _conflict_state()
            updated = _resolve(original, version, state)
        else:
            if args.topic is None or args.message is None:
                parser.error("请提供主题和说明")
            updated = add_topic(original, version, args.category, args.topic, args.message, args.pr)
        if updated == original:
            print("已有相同条目，无需修改。")
        elif args.write:
            _atomic_write(path, original, updated, state)
            if state:
                print("已写入 CHANGELOG.md，未暂存。请核对后自行暂存。")
        else:
            sys.stdout.writelines(unified_diff(original.splitlines(True), updated.splitlines(True),
                                               fromfile="a/CHANGELOG.md", tofile="b/CHANGELOG.md"))
    except (OSError, ValueError) as error:
        parser.error(str(error))


if __name__ == "__main__":
    sys.stdout.reconfigure(encoding="utf-8")
    main()
