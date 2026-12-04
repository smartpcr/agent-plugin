package secret

import "github.com/smartpcr/agent-plugin/src/go/cordis"

// Key is the service key of the process's one secret store. The component that
// owns the store provides it; consumers such as human.secret.redact inject it.
var Key = cordis.NewServiceKey[*Store]("secret.store")

// Lookup reads one name of the launch environment snapshot: the process
// environment, then the project .env, then the home .env.
type Lookup func(name string) (string, bool)

// LaunchKey is the launch environment snapshot boot provides, which the store's
// owner reads after its managed store (DH-ADR-HUMAN-7's resolution order).
var LaunchKey = cordis.NewServiceKey[Lookup]("secret.launch-env")
