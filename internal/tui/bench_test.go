package tui

import (
	"fmt"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"ritam/internal/domain"
)

func BenchmarkView(b *testing.B) {
	m := busyModel()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = m.View()
	}
}

// BenchmarkViewColour is BenchmarkView under a colour profile. A test process
// has no TTY, so lipgloss renders plain text and the benchmark above never pays
// for style rendering, which real terminals do on every cell.
func BenchmarkViewColour(b *testing.B) {
	saved := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.ANSI256)
	defer lipgloss.SetColorProfile(saved)

	m := busyModel()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = m.View()
	}
}

// BenchmarkRealisticView is one frame of a long task. realisticModel has
// your own messages, markdown reports, long text to wrap and a ledger of
// requests, which busyModel's one-line messages never reach.
func BenchmarkRealisticView(b *testing.B) {
	for _, n := range []int{500, 1000, 2000} {
		b.Run(fmt.Sprintf("messages=%d", n), func(b *testing.B) {
			m := realisticModel(n)
			b.ReportAllocs()
			for b.Loop() {
				_ = m.View()
			}
		})
	}
}

// BenchmarkRealisticKeyJ is a key press in a long task: j moves the
// conversation selection, and the frame after it is drawn.
func BenchmarkRealisticKeyJ(b *testing.B) {
	m := handPaced(realisticModel(1000))
	m.follow = false
	m.convSel = 500
	b.ReportAllocs()
	for b.Loop() {
		n, _ := key(m, "j")
		_ = n.View()
	}
}

// BenchmarkRealisticEvent is an event in a long task: an agent's tool call
// arrives, and the frame after it is drawn.
func BenchmarkRealisticEvent(b *testing.B) {
	m := realisticModel(1000)
	ev := domainEventMsg(domain.Event{Type: domain.EvtToolCall, TaskID: "TASK-001", AgentID: "codex",
		Timestamp: time.Now(), Summary: "codex Bash: go test ./billing/..."})
	b.ReportAllocs()
	for b.Loop() {
		n, _ := m.Update(ev)
		_ = n.View()
	}
}
