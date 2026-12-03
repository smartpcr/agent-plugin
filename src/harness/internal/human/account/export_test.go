package account

import "testing"

// EnableSignIn lifts the M4-DIS-1 gate for one test, so the dormant flow is
// exercised against a fake vendor.
func EnableSignIn(t *testing.T) {
	signInEnabled = true
	t.Cleanup(func() { signInEnabled = SignInAvailable })
}

// CancelRemote is cancelRemote, for a test racing it against Close.
func (s *SignIn) CancelRemote(id, verifier string) { s.cancelRemote(id, verifier) }
