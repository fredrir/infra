package policy

import (
	"testing"
)

func TestLLMDeploymentsPassWorkloadIsolation(t *testing.T) {
	t.Parallel()
	e := newEvaluator(t)
	for _, resource := range renderedTree(t, "platform", "platform/components/llm") {
		if resource["kind"] != "Deployment" {
			continue
		}
		pod := clone(at(resource, "spec", "template")).(object)
		if !e.admitted([]string{"workload-isolation"}, pod, "llm", reconciler, "CREATE", nil) {
			t.Errorf("%s is rejected by workload-isolation", at(resource, "metadata", "name"))
		}
	}
}

func TestParserGatewayEgressAdmission(t *testing.T) {
	t.Parallel()
	e := newEvaluator(t)
	var policy object
	for _, resource := range renderedTree(t, "platform", "platform/projects/llunde-pyparser") {
		if resource["kind"] == "NetworkPolicy" && at(resource, "metadata", "name") == "llm-gateway-egress" {
			policy = resource
		}
	}
	if policy == nil {
		t.Skip("llunde-pyparser renders no llm-gateway-egress NetworkPolicy")
	}
	boundary := []string{"project-network-boundary"}
	if !e.admitted(boundary, policy, "llunde-pyparser", reconciler, "CREATE", nil) {
		t.Fatal("approved gateway egress rejected")
	}
	if e.admitted(boundary, policy, "llunde-pyparser", projectRunner, "CREATE", nil) || e.admitted(boundary, policy, "portfolio", reconciler, "CREATE", nil) {
		t.Fatal("gateway egress granted outside its owner or namespace")
	}
	for name, mutate := range map[string]func(object){
		"other port":     func(p object) { set(p, 8080, "spec", "egress", 0, "ports", 0, "port") },
		"port range":     func(p object) { set(p, 4001, "spec", "egress", 0, "ports", 0, "endPort") },
		"other protocol": func(p object) { set(p, "UDP", "spec", "egress", 0, "ports", 0, "protocol") },
		"any namespace":  func(p object) { set(p, object{}, "spec", "egress", 0, "to", 0, "namespaceSelector") },
		"other workload": func(p object) {
			set(p, "postgres", "spec", "egress", 0, "to", 0, "podSelector", "matchLabels", "app.kubernetes.io/name")
		},
		"other client": func(p object) {
			set(p, "database", "spec", "podSelector", "matchLabels", "app.kubernetes.io/component")
		},
		"other policy": func(p object) { set(p, "application-egress", "metadata", "name") },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := clone(policy).(object)
			mutate(candidate)
			if e.admitted(boundary, candidate, "llunde-pyparser", reconciler, "CREATE", nil) {
				t.Fatal("gateway egress escape admitted")
			}
		})
	}
}
