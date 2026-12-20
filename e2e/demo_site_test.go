// SPDX-License-Identifier: Apache-2.0

package e2e

import (
	"encoding/json"
	"strconv"
	"strings"
)

// demoSite is a made-up cluster for the demo's site map (ADR-0024): what the
// in-cluster collector would send, as the owner's one-off collection. Five
// namespaces: an ingress proxy in front of the weather station and its
// dashboards, the station's backups going to a backup vault, the station
// sending readings to an outside service, and Argo CD deploying each. No
// real site's names.
func demoSite() string {
	wl := func(kind, ns, name, app, image, mem string, replicas int, extra string) string {
		spec := `"template":{"metadata":{"labels":{"app":"` + name + `","argocd.argoproj.io/instance":"` + app + `"}},
		  "spec":{` + extra + `"containers":[{"name":"` + name + `","image":"` + image + `","resources":{"requests":{"memory":"` + mem + `"}}}]}}`
		if kind == "cronjobs" {
			spec = `"schedule":"30 3 * * *","jobTemplate":{"spec":{` + spec + `}}`
		} else if replicas > 0 {
			spec = `"replicas":` + strconv.Itoa(replicas) + `,` + spec
		}
		return `{"metadata":{"name":"` + name + `","namespace":"` + ns + `","labels":{"argocd.argoproj.io/instance":"` + app + `"}},"spec":{` + spec + `}}`
	}
	svc := func(ns, name, port string) string {
		return `{"metadata":{"name":"` + name + `","namespace":"` + ns + `"},"spec":{"selector":{"app":"` + name + `"},"ports":[{"port":` + port + `}]}}`
	}
	app := func(name, project, dest, path string) string {
		return `{"metadata":{"name":"` + name + `","namespace":"argocd"},"spec":{"project":"` + project + `",
		  "source":{"repoURL":"https://git.example/apps/` + path + `.git","path":".","targetRevision":"main"},"destination":{"namespace":"` + dest + `"}},
		  "status":{"sync":{"status":"Synced"},"health":{"status":"Healthy"}}}`
	}
	fromNS := func(ns string) string {
		return `{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"` + ns + `"}}}`
	}
	m := map[string][]string{
		"namespaces": {`{"metadata":{"name":"ingress"}}`, `{"metadata":{"name":"weather"}}`, `{"metadata":{"name":"monitoring"}}`,
			`{"metadata":{"name":"backups"}}`, `{"metadata":{"name":"argocd"}}`},
		"deployments": {
			wl("deployments", "ingress", "proxy", "ingress", "registry.example/proxy:3.2", "128Mi", 2, ""),
			wl("deployments", "weather", "station", "weather-station", "registry.example/weather-station:1.8.0", "96Mi", 1, `"volumes":[{"name":"data","persistentVolumeClaim":{"claimName":"readings"}}],`),
			wl("deployments", "monitoring", "dashboards", "monitoring", "registry.example/dashboards:11", "256Mi", 1, ""),
			wl("deployments", "backups", "vault", "backups", "registry.example/backup-vault:2.4", "192Mi", 1, `"volumes":[{"name":"repo","persistentVolumeClaim":{"claimName":"vault-repo"}}],`),
			wl("deployments", "argocd", "argocd-server", "argocd", "registry.example/argocd:3.1", "256Mi", 1, ""),
		},
		"statefulsets": {wl("statefulsets", "monitoring", "metrics", "monitoring", "registry.example/metrics:3.4", "1Gi", 1, "")},
		"cronjobs":     {wl("cronjobs", "weather", "backup", "weather-station", "registry.example/weather-station:1.8.0", "64Mi", 0, `"volumes":[{"name":"data","persistentVolumeClaim":{"claimName":"readings"}}],`)},
		"daemonsets":   {},
		"services": {svc("ingress", "proxy", "443"), svc("weather", "station", "8080"), svc("monitoring", "dashboards", "3000"),
			svc("monitoring", "metrics", "9090"), svc("backups", "vault", "8000"), svc("argocd", "argocd-server", "443")},
		"ingresses": {
			`{"metadata":{"name":"station","namespace":"weather"},"spec":{"rules":[{"host":"weather.example.net","http":{"paths":[{"path":"/","backend":{"service":{"name":"station","port":{"number":8080}}}}]}}]}}`,
			`{"metadata":{"name":"dashboards","namespace":"monitoring"},"spec":{"rules":[{"host":"dashboards.example.net","http":{"paths":[{"path":"/","backend":{"service":{"name":"dashboards","port":{"number":3000}}}}]}}]}}`,
		},
		"persistentvolumeclaims": {
			`{"metadata":{"name":"readings","namespace":"weather"},"spec":{"storageClassName":"fast-ssd","resources":{"requests":{"storage":"2Gi"}}}}`,
			`{"metadata":{"name":"vault-repo","namespace":"backups"},"spec":{"storageClassName":"bulk","resources":{"requests":{"storage":"200Gi"}}}}`,
			`{"metadata":{"name":"metrics-data","namespace":"monitoring"},"spec":{"storageClassName":"fast-ssd","resources":{"requests":{"storage":"20Gi"}}}}`,
		},
		"storageclasses": {`{"metadata":{"name":"fast-ssd"},"provisioner":"block.csi.example"}`, `{"metadata":{"name":"bulk"},"provisioner":"block.csi.example"}`},
		"pods":           {},
		"applications": {app("weather-station", "apps", "weather", "station-deploy"), app("monitoring", "platform", "monitoring", "monitoring"),
			app("ingress", "platform", "ingress", "ingress"), app("backups", "platform", "backups", "backups")},
		"networkpolicies": {
			`{"metadata":{"name":"station-in","namespace":"weather"},"spec":{"podSelector":{"matchLabels":{"app":"station"}},"policyTypes":["Ingress"],
			  "ingress":[{"from":[` + fromNS("ingress") + `],"ports":[{"port":8080,"protocol":"TCP"}]},{"from":[` + fromNS("monitoring") + `],"ports":[{"port":8080,"protocol":"TCP"}]}]}}`,
			`{"metadata":{"name":"dashboards-in","namespace":"monitoring"},"spec":{"podSelector":{"matchLabels":{"app":"dashboards"}},"policyTypes":["Ingress"],
			  "ingress":[{"from":[` + fromNS("ingress") + `],"ports":[{"port":3000,"protocol":"TCP"}]}]}}`,
			`{"metadata":{"name":"vault-in","namespace":"backups"},"spec":{"podSelector":{"matchLabels":{"app":"vault"}},"policyTypes":["Ingress"],
			  "ingress":[{"from":[` + fromNS("weather") + `],"ports":[{"port":8000,"protocol":"TCP"}]}]}}`,
		},
		"ciliumnetworkpolicies": {
			`{"metadata":{"name":"station-out","namespace":"weather"},"spec":{"endpointSelector":{"matchLabels":{"app":"station"}},
			  "egress":[{"toFQDNs":[{"matchName":"api.weather-data.example"}],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]}]}}`,
			`{"metadata":{"name":"backup-out","namespace":"weather"},"spec":{"endpointSelector":{"matchLabels":{"app":"backup"}},
			  "egress":[{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"backups","app":"vault"}}],"toPorts":[{"ports":[{"port":"8000","protocol":"TCP"}]}]}]}}`,
			`{"metadata":{"name":"argocd-out","namespace":"argocd"},"spec":{"endpointSelector":{},
			  "egress":[{"toEntities":["kube-apiserver"]},{"toFQDNs":[{"matchName":"git.example"}],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]}]}}`,
		},
	}
	out := map[string]json.RawMessage{}
	for k, objs := range m {
		out[k] = json.RawMessage(`{"items":[` + strings.Join(objs, ",") + `]}`)
	}
	b, _ := json.Marshal(map[string]any{"source": "kubectl@demo", "lists": out})
	return string(b)
}
