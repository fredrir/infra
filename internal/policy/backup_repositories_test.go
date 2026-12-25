package policy

import (
	"testing"
)

var primaryBackupProjects = map[string]string{"llunde-pyparser": "parser", "y": "y", "portfolio": "portfolio"}

func backupObjectStoreEgress(name, workload string) object {
	return object{"metadata": object{"name": name}, "spec": object{
		"podSelector": object{"matchLabels": object{"app.kubernetes.io/name": workload}},
		"egress": []any{object{
			"to":    []any{object{"namespaceSelector": object{"matchLabels": object{"kubernetes.io/metadata.name": "object-store"}}, "podSelector": object{"matchLabels": object{"app.kubernetes.io/name": "seaweedfs", "app.kubernetes.io/instance": "hel1"}}}},
			"ports": []any{object{"port": 8333, "protocol": "TCP"}},
		}},
	}}
}

func TestBackupObjectStoreEgressAdmission(t *testing.T) {
	e := newEvaluator(t)
	boundary := []string{"project-network-boundary"}
	policies := map[string]string{"backup-object-store-egress": "data-backup", "maintenance-object-store-egress": "repository-maintenance"}
	for namespace := range primaryBackupProjects {
		for _, resource := range renderedTree(t, "platform", "platform/projects/"+namespace) {
			name, _ := lookup(resource, "metadata", "name").(string)
			if _, ok := policies[name]; resource["kind"] != "NetworkPolicy" || !ok {
				continue
			}
			if !e.admitted(boundary, resource, namespace, reconciler, "CREATE", nil) {
				t.Errorf("project-network-boundary rejects the rendered %s/%s", namespace, name)
			}
		}
	}
	for name, workload := range policies {
		other := map[string]string{"data-backup": "repository-maintenance", "repository-maintenance": "data-backup"}[workload]
		for namespace := range primaryBackupProjects {
			if !e.admitted(boundary, backupObjectStoreEgress(name, workload), namespace, reconciler, "CREATE", nil) {
				t.Errorf("%s rejected in %s", name, namespace)
			}
		}
		if e.admitted(boundary, backupObjectStoreEgress(name, workload), "llunde", reconciler, "CREATE", nil) {
			t.Errorf("%s admitted outside the primary backup projects", name)
		}
		if e.admitted(boundary, backupObjectStoreEgress(name, workload), "y", projectRunner, "CREATE", nil) {
			t.Errorf("project runner granted %s", name)
		}
		for mutation, mutate := range map[string]func(object){
			"other name":       func(p object) { set(p, "object-store-egress", "metadata", "name") },
			"application pods": func(p object) { set(p, "application", "spec", "podSelector", "matchLabels", "app.kubernetes.io/name") },
			"extra pod label":  func(p object) { set(p, "y", "spec", "podSelector", "matchLabels", "app.kubernetes.io/part-of") },
			"every pod":        func(p object) { set(p, object{}, "spec", "podSelector") },
			"pod expression": func(p object) {
				set(p, []any{object{"key": "tier", "operator": "Exists"}}, "spec", "podSelector", "matchExpressions")
			},
			"other cell": func(p object) {
				set(p, "nl", "spec", "egress", 0, "to", 0, "podSelector", "matchLabels", "app.kubernetes.io/instance")
			},
			"any cell pod":      func(p object) { set(p, object{}, "spec", "egress", 0, "to", 0, "podSelector") },
			"any namespace":     func(p object) { set(p, object{}, "spec", "egress", 0, "to", 0, "namespaceSelector") },
			"gRPC port":         func(p object) { set(p, 18334, "spec", "egress", 0, "ports", 0, "port") },
			"port range":        func(p object) { set(p, 18334, "spec", "egress", 0, "ports", 0, "endPort") },
			"UDP":               func(p object) { set(p, "UDP", "spec", "egress", 0, "ports", 0, "protocol") },
			"extra port":        func(p object) { appendAt(p, object{"port": 9327}, "spec", "egress", 0, "ports") },
			"no ports":          func(p object) { delete(at(p, "spec", "egress", 0).(object), "ports") },
			"swapped workloads": func(p object) { set(p, other, "spec", "podSelector", "matchLabels", "app.kubernetes.io/name") },
		} {
			p := backupObjectStoreEgress(name, workload)
			mutate(p)
			if e.admitted(boundary, p, "y", reconciler, "CREATE", nil) {
				t.Errorf("%s with %s admitted", name, mutation)
			}
		}
	}
}
