package jobqueue

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/robfig/cron/v3"
)

var _ = Describe("schedule jitter", func() {
	It("leaves the schedule untouched when jitter is disabled", func() {
		inner, err := cron.ParseStandard("@every 1h")
		Expect(err).NotTo(HaveOccurred())
		Expect(withJitter(inner, "one/pb", 0)).To(Equal(inner))
		Expect(withJitter(inner, "one/pb", -time.Minute)).To(Equal(inner))
	})

	It("gives each job a stable offset inside the window", func() {
		inner, err := cron.ParseStandard("0 3 * * *") // daily at 03:00 local
		Expect(err).NotTo(HaveOccurred())
		const jitter = 10 * time.Minute

		// Anchor the base an hour after an occurrence so no occurrence can
		// fall inside the offset window regardless of the time zone.
		base := inner.Next(time.Now()).Add(time.Hour)
		plain := inner.Next(base)

		offsetOf := func(key string) time.Duration {
			return withJitter(inner, key, jitter).Next(base).Sub(plain)
		}
		Expect(offsetOf("one/pb")).To(Equal(offsetOf("one/pb")), "the offset is stable per job")

		seen := map[time.Duration]bool{}
		for _, key := range []string{"a/pb", "b/pb", "c/pb", "d/pb", "e/pb", "f/pb", "g/pb", "h/pb"} {
			offset := offsetOf(key)
			Expect(offset).To(BeNumerically(">=", 0))
			Expect(offset).To(BeNumerically("<", jitter))
			seen[offset] = true
		}
		Expect(len(seen)).To(BeNumerically(">=", 2), "jobs sharing a schedule spread across the window")
	})

	It("shifts every occurrence of an absolute schedule by the same offset", func() {
		inner, err := cron.ParseStandard("0 3 * * *")
		Expect(err).NotTo(HaveOccurred())
		const jitter = 5 * time.Minute
		wrapped := withJitter(inner, "one/pb", jitter)

		// The offset of the first occurrence, measured against the plain
		// schedule queried at the same instant.
		base := inner.Next(time.Now()).Add(time.Hour)
		prev := wrapped.Next(base)
		offset := prev.Sub(inner.Next(base))
		Expect(offset).To(BeNumerically(">=", 0))
		Expect(offset).To(BeNumerically("<", jitter))

		// Each following occurrence is the plain schedule's next occurrence
		// plus the same offset: the period is preserved and no run is
		// skipped or repeated.
		for i := 0; i < 5; i++ {
			next := wrapped.Next(prev)
			Expect(next.Sub(inner.Next(prev))).To(Equal(offset), "occurrence %d keeps the offset", i)
			prev = next
		}
	})

	It("spreads @every jobs by shifting their first run only", func() {
		inner, err := cron.ParseStandard("@every 1h")
		Expect(err).NotTo(HaveOccurred())
		const jitter = 10 * time.Minute
		wrapped := withJitter(inner, "one/pb", jitter)

		start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
		first := wrapped.Next(start)
		Expect(first.Sub(start.Add(time.Hour))).To(BeNumerically(">=", 0))
		Expect(first.Sub(start.Add(time.Hour))).To(BeNumerically("<", jitter))

		// The period is untouched afterwards: no drift, no accumulation.
		// ConstantDelaySchedule rounds each occurrence down to a whole
		// second, so the run after the shifted first one lands within a
		// second of the plain period; once aligned the gap is exact.
		second := wrapped.Next(first)
		Expect(second.Sub(first)).To(BeNumerically(">", time.Hour-time.Second))
		Expect(second.Sub(first)).To(BeNumerically("<=", time.Hour))
		third := wrapped.Next(second)
		Expect(third.Sub(second)).To(Equal(time.Hour))
		fourth := wrapped.Next(third)
		Expect(fourth.Sub(third)).To(Equal(time.Hour))
	})

	It("caps the window to a fraction of the schedule period", func() {
		inner, err := cron.ParseStandard("@every 1m")
		Expect(err).NotTo(HaveOccurred())
		Expect(schedulePeriod(inner)).To(Equal(time.Minute))

		// A one hour window on a one minute schedule is capped to
		// period/jitterMaxFraction, so the first run cannot shift by more
		// than the cap even though the raw hash offset would be larger.
		start := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
		first := withJitter(inner, "one/pb", time.Hour).Next(start)
		Expect(first.Sub(start.Add(time.Minute))).To(BeNumerically("<", time.Minute/jitterMaxFraction))
	})
})
