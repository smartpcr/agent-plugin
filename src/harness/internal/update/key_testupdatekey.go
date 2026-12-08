//go:build dsh_testupdatekey

package update

// TestKeyID names the test update key. Only a binary built with the
// dsh_testupdatekey tag trusts it (D-M5-6): the gate's and the guarded runs'
// feeds are signed with its private half, committed under
// internal/testkit/updatefeed/testdata, so the key is for tests only.
const TestKeyID = "dsh-test-update-1"

// testPublicKey is internal/testkit/updatefeed/testdata/test.pub.
const testPublicKey = "k+26pFmLVqX/W0Va8detKGfYX09FTS7WtiIbvcPbRRI="

func init() { compiled = TrustRoot{Keys: []Key{mustKey(TestKeyID, testPublicKey)}} }
