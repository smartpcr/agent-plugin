package schedule

import (
	"context"
	"time"
)

// SetReceiptFault makes s's receipts fail while f returns an error.
func SetReceiptFault(s *Store, f func() error) { s.receiptFault = f }

// NextWake is s's wait before its next pass at now.
func NextWake(s *Service, now time.Time) time.Duration { return s.nextWake(context.Background(), now) }
