package policy

import "github.com/wslkit/skrog/internal/apibody"

// Exec admission control (#581).
//
// deny-privileged was judged only at container create, so `docker exec
// --privileged` into any running container got the same thing: a process with
// every capability, no seccomp filter and no AppArmor profile, inside a
// container the rule had let start precisely because it was not privileged.
// Same request, two endpoints, and only one of them asked.
//
// The exec-create body is small and carries one field any rule here reads.
// `User: "root"` is deliberately not judged: root inside an unprivileged
// container is the ordinary case, and no rule in this vocabulary forbids it at
// create either.

// DenyExec judges a POST /containers/{id}/exec body.
func (r Rules) DenyExec(body map[string]any) (reason string, denied bool) {
	if !r.DenyPrivileged {
		return "", false
	}
	if priv, _ := apibody.Field(body, "Privileged"); truthy(priv) {
		return "policy denies docker exec --privileged: it turns off container isolation " +
			"for the process, as --privileged does for a container", true
	}
	return "", false
}

// DenyExec on the Watcher, which is what the bridge installs as its gate.
// Carries the unreadable-file refusal every other Watcher method does (#254).
func (w *Watcher) DenyExec(body map[string]any) (string, bool) {
	if err := w.Unavailable(); err != nil {
		return unreadableRules(err), true
	}
	return w.Rules().DenyExec(body)
}
