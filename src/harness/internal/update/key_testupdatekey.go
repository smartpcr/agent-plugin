//go:build dsh_testupdatekey

package update

// TestKeyID names the test update key. Only a binary built with the
// dsh_testupdatekey tag trusts it (D-M5-6): the gate's and the guarded runs'
// feeds are signed with its private half, committed under
// internal/testkit/updatefeed/testdata, so the key is for tests only.
const TestKeyID = "dsh-test-update-1"

// testPublicKey is internal/testkit/updatefeed/testdata/test.pub.
const testPublicKey = "b22d5f7ed035f359f7df7912f0af620f2c3b19a15d55bdbc99aba97993e33cc3"

func init() { compiled = TrustRoot{Keys: []Key{mustKey(TestKeyID, testPublicKey)}} }
