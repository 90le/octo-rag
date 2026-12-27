package issues

import (
	"context"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
)

// EnrichIssuesNames executes the EnrichIssuesNames operation on Service.
func (s *Service) EnrichIssuesNames(ctx context.Context, tenant uint64, issues []shared.Issue) {
	if len(issues) == 0 {
		return
	}
	byChannel := map[string][]string{}
	for _, iss := range issues {
		if iss.ReporterUID != "" && (iss.ReporterName == "" || iss.ReporterName == iss.ReporterUID) {
			byChannel[iss.ChannelID] = append(byChannel[iss.ChannelID], iss.ReporterUID)
		}
	}
	if len(byChannel) == 0 {
		return
	}
	resolved := map[string]string{}
	for chID, uids := range byChannel {
		for uid, nick := range s.ResolveOctoNicknames(ctx, tenant, chID, uids) {
			if nick != "" {
				resolved[uid] = nick
			}
		}
	}
	if len(resolved) == 0 {
		return
	}
	for i := range issues {
		if nick := resolved[issues[i].ReporterUID]; nick != "" &&
			(issues[i].ReporterName == "" || issues[i].ReporterName == issues[i].ReporterUID) {
			issues[i].ReporterName = nick
		}
	}
}

// EnrichIssueEventsNames executes the EnrichIssueEventsNames operation on Service.
func (s *Service) EnrichIssueEventsNames(ctx context.Context, tenant uint64, channelID string, events []shared.IssueEvent) {
	if len(events) == 0 {
		return
	}
	consoleIDs := make([]string, 0, len(events))
	octoIDs := make([]string, 0, len(events))
	for _, ev := range events {
		if ev.ActorUID != "" && (ev.ActorName == "" || ev.ActorName == ev.ActorUID) {
			consoleIDs = append(consoleIDs, ev.ActorUID)
			octoIDs = append(octoIDs, ev.ActorUID)
		}
	}
	if len(consoleIDs) == 0 {
		return
	}
	consoleNames := s.ResolveConsoleUserNames(ctx, consoleIDs)
	missingForOcto := make([]string, 0, len(octoIDs))
	for _, id := range octoIDs {
		if consoleNames[id] == "" {
			missingForOcto = append(missingForOcto, id)
		}
	}
	octoNames := s.ResolveOctoNicknames(ctx, tenant, channelID, missingForOcto)
	for i := range events {
		uid := events[i].ActorUID
		if uid == "" || (events[i].ActorName != "" && events[i].ActorName != uid) {
			continue
		}
		if name := consoleNames[uid]; name != "" {
			events[i].ActorName = name
		} else if nick := octoNames[uid]; nick != "" {
			events[i].ActorName = nick
		}
	}
}
