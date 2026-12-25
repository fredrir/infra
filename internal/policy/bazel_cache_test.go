package policy

import (
	"testing"
)

const bazelCache = "platform/components/bazel-cache"

func bazelCacheStatefulSet(t *testing.T) (object, string) {
	t.Helper()
	var statefulSet object
	var filter string
	for _, item := range renderedTree(t, bazelCache, bazelCache) {
		switch item["kind"] {
		case "StatefulSet":
			statefulSet = item
		case "ConfigMap":
			filter, _ = at(item, "data", "nginx.conf").(string)
		}
	}
	if statefulSet == nil || filter == "" {
		t.Fatal("bazel cache renders no StatefulSet or filter")
	}
	return statefulSet, filter
}

func TestBazelCacheHostNetworkAdmission(t *testing.T) {
	t.Parallel()
	e := newEvaluator(t)
	statefulSet, _ := bazelCacheStatefulSet(t)
	pod := clone(at(statefulSet, "spec", "template")).(object)
	const policy = "bazel-cache-host-network"
	review := func(resource, operation string, candidate, old object) bool {
		return !e.intercepts(policy, resource, operation) || e.admitted([]string{policy}, candidate, "bazel-cache", "system:serviceaccount:flux-system:platform-reconciler", operation, old)
	}
	if !review("pods", "CREATE", pod, nil) {
		t.Fatal("bazel cache pod rejected by its own policy")
	}
	for name, mutate := range map[string]func(object){
		"host path": func(p object) {
			appendAt(p, object{"name": "host", "hostPath": object{"path": "/"}}, "spec", "volumes")
		},
		"host PID":                func(p object) { set(p, true, "spec", "hostPID") },
		"service account token":   func(p object) { set(p, true, "spec", "automountServiceAccountToken") },
		"root pod":                func(p object) { set(p, false, "spec", "securityContext", "runAsNonRoot") },
		"root pod user":           func(p object) { set(p, 0, "spec", "securityContext", "runAsUser") },
		"unconfined pod seccomp":  func(p object) { set(p, object{"type": "Unconfined"}, "spec", "securityContext", "seccompProfile") },
		"unconfined pod AppArmor": func(p object) { set(p, object{"type": "Unconfined"}, "spec", "securityContext", "appArmorProfile") },
		"pod SELinux type":        func(p object) { set(p, object{"type": "spc_t"}, "spec", "securityContext", "seLinuxOptions") },
		"sysctl": func(p object) {
			set(p, []any{object{"name": "kernel.shm_rmid_forced", "value": "0"}}, "spec", "securityContext", "sysctls")
		},
		"missing limits": func(p object) {
			set(p, object{"requests": object{"cpu": "10m", "memory": "8Mi"}}, "spec", "containers", 1, "resources")
		},
		"missing memory limit":     func(p object) { set(p, object{"cpu": "500m"}, "spec", "containers", 1, "resources", "limits") },
		"shared process namespace": func(p object) { set(p, true, "spec", "shareProcessNamespace") },
	} {
		candidate := clone(pod).(object)
		mutate(candidate)
		if review("pods", "CREATE", candidate, nil) {
			t.Errorf("%s admitted", name)
		}
	}
	debugger := func() object {
		return object{"name": "debug", "image": at(pod, "spec", "containers", 1, "image"), "securityContext": object{
			"allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true, "capabilities": object{"drop": []any{"ALL"}},
		}}
	}
	placements := map[string]func(mutate func(object)) bool{
		"container": func(mutate func(object)) bool {
			candidate := clone(pod).(object)
			mutate(at(candidate, "spec", "containers", 0).(object))
			return review("pods", "CREATE", candidate, nil)
		},
		"init container": func(mutate func(object)) bool {
			candidate, init := clone(pod).(object), debugger()
			mutate(init)
			set(candidate, []any{init}, "spec", "initContainers")
			return review("pods", "CREATE", candidate, nil)
		},
		"ephemeral container": func(mutate func(object)) bool {
			candidate, debug := clone(pod).(object), debugger()
			mutate(debug)
			set(candidate, []any{debug}, "spec", "ephemeralContainers")
			return review("pods/ephemeralcontainers", "UPDATE", candidate, pod)
		},
	}
	for name, mutate := range map[string]func(object){
		"mounted cache volume": func(c object) {
			set(c, []any{object{"name": "data", "mountPath": "/data", "readOnly": true}}, "volumeMounts")
		},
		"mounted bazel-remote socket": func(c object) {
			set(c, []any{object{"name": "sockets", "mountPath": "/run/bazel-remote"}}, "volumeMounts")
		},
		"bazel-remote as target": func(c object) { set(c, "bazel-remote", "targetContainerName") },
	} {
		if placements["ephemeral container"](mutate) {
			t.Errorf("ephemeral container with %s admitted", name)
		}
	}
	for placement, admitted := range placements {
		if !admitted(func(object) {}) {
			t.Errorf("compliant %s rejected", placement)
		}
		for name, mutate := range map[string]func(object){
			"privileged":         func(c object) { set(c, true, "securityContext", "privileged") },
			"escalation":         func(c object) { set(c, true, "securityContext", "allowPrivilegeEscalation") },
			"added capability":   func(c object) { set(c, []any{"NET_ADMIN"}, "securityContext", "capabilities", "add") },
			"kept capabilities":  func(c object) { set(c, object{}, "securityContext", "capabilities") },
			"writable root":      func(c object) { set(c, false, "securityContext", "readOnlyRootFilesystem") },
			"root user":          func(c object) { set(c, 0, "securityContext", "runAsUser") },
			"root allowed":       func(c object) { set(c, false, "securityContext", "runAsNonRoot") },
			"unconfined seccomp": func(c object) { set(c, object{"type": "Unconfined"}, "securityContext", "seccompProfile") },
			"unconfined AppArmor": func(c object) {
				set(c, object{"type": "Unconfined"}, "securityContext", "appArmorProfile")
			},
			"SELinux type": func(c object) { set(c, object{"type": "spc_t"}, "securityContext", "seLinuxOptions") },
			"host port": func(c object) {
				set(c, []any{object{"containerPort": 22, "hostPort": 22}}, "ports")
			},
			"sysadmin debug profile": func(c object) { set(c, object{"privileged": true}, "securityContext") },
			"root debug container": func(c object) {
				set(c, object{"runAsUser": 0, "runAsNonRoot": false, "allowPrivilegeEscalation": true, "seccompProfile": object{"type": "Unconfined"}}, "securityContext")
			},
		} {
			if admitted(mutate) {
				t.Errorf("%s with %s admitted", placement, name)
			}
		}
	}
}
