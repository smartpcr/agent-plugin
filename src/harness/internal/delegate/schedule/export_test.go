package schedule

// SetReceiptFault makes s's receipts fail while f returns an error.
func SetReceiptFault(s *Store, f func() error) { s.receiptFault = f }
