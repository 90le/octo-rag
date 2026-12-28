package event

import (
	"context"
	"sync/atomic"
	"testing"
)

func TestEventHandlerSnapshot(t *testing.T) {
	for _, method := range []string{"Emit", "EmitAndWait"} {
		t.Run(method, func(t *testing.T) {
			bus := NewEventBus()
			emit := bus.Emit
			if method == "EmitAndWait" {
				emit = bus.EmitAndWait
			}
			var original, replacement atomic.Int32
			next := func(context.Context, Event) error { replacement.Add(1); return nil }
			bus.On(EventStop, func(context.Context, Event) error {
				bus.Off(EventStop)
				bus.On(EventStop, next)
				return nil
			})
			bus.On(EventStop, func(context.Context, Event) error { original.Add(1); return nil })
			if err := emit(t.Context(), Event{Type: EventStop}); err != nil {
				t.Fatal(err)
			}
			if original.Load() != 1 || replacement.Load() != 0 {
				t.Fatal("registration changed during dispatch")
			}
			if err := emit(t.Context(), Event{Type: EventStop}); err != nil {
				t.Fatal(err)
			}
			if original.Load() != 1 || replacement.Load() != 1 {
				t.Fatal("next dispatch missed replacement")
			}
		})
	}
}

func TestEventHandlerSnapshotOwnsBackingArray(t *testing.T) {
	bus := NewEventBus()
	bus.On(EventStop, func(context.Context, Event) error { return nil })
	snapshot := bus.handlerSnapshot(EventStop)
	snapshot[0] = nil
	if bus.handlerSnapshot(EventStop)[0] == nil {
		t.Fatal("snapshot aliases registered handlers")
	}
}
