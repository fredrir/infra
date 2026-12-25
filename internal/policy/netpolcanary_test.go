package policy

import (
	"testing"
)

func TestCanaryEgressPolicyAdmission(t *testing.T) {
	t.Parallel()
	e := newEvaluator(t)
	for tree, path := range map[string]string{"platform/components": "platform/components/runners", "platform": "platform/projects"} {
		for _, resource := range renderedTree(t, tree, path) {
			if resource["kind"] != "NetworkPolicy" || at(resource, "metadata", "name") != "netpol-gate" {
				continue
			}
			namespace := at(resource, "metadata", "namespace")
			if !e.project("project-network-boundary", resource) {
				t.Errorf("%s: project-network-boundary rejects the canary egress policy", namespace)
			}
			escape := clone(resource).(object)
			set(escape, 8081, "spec", "egress", 0, "ports", 0, "port")
			if e.project("project-network-boundary", escape) {
				t.Errorf("%s: project-network-boundary admits the canary egress policy on port 8081", namespace)
			}
		}
	}
	old := object{"metadata": object{"name": "netpol-gate"}}
	if e.admitted([]string{"project-baseline-owner"}, object{}, "portfolio", projectRunner, "DELETE", old) {
		t.Error("project-baseline-owner lets a project runner delete the canary egress policy")
	}
}
