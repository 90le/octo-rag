package im

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type receiptProgressLog struct{ events []OutputProgress }

func (l *receiptProgressLog) ReportOutput(o OutputProgress) { l.events = append(l.events, o) }

func TestOutputReceiptsCountEachOriginalOnce(t *testing.T) {
	log := &receiptProgressLog{}
	ctx := withIMTurnState(context.Background(), func(s *imTurnState) {
		s.processingProgress = log
	})
	receipt := outputReceipts(ctx, 3)
	receipt(-1, "sent")
	receipt(3, "sent")
	receipt(0, outputDeliveryState(nil))
	receipt(0, "sent")
	receipt(1, outputDeliveryState(context.DeadlineExceeded))
	receipt(1, "failed")
	receipt(2, "failed")
	require.Equal(t, []OutputProgress{{Sent: 1}, {Uncertain: 1}, {Failed: 1}}, log.events)
}
