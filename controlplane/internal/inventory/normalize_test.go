// SPDX-License-Identifier: Apache-2.0

package inventory

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func items(objs ...string) json.RawMessage {
	return json.RawMessage(`{"items":[` + strings.Join(objs, ",") + `]}`)
}

// A small cluster: one app deployed by Argo (Deployment + Service + Ingress +
// PVC), a StatefulSet with claim templates, a CronJob, a stray pod and a
// Service that selects nothing. Secret-looking fields are present in the
// input and must not appear in the output.
func fixture() map[string]json.RawMessage {
	return map[string]json.RawMessage{
		KindNamespace: items(`{"metadata":{"name":"shop"}}`, `{"metadata":{"name":"db"}}`),
		KindDeployment: items(`{"metadata":{"name":"web","namespace":"shop","labels":{"argocd.argoproj.io/instance":"shop","app.kubernetes.io/part-of":"shop"},
		  "annotations":{"secret-note":"hunter2"}},
		 "spec":{"replicas":2,"template":{"metadata":{"labels":{"app":"web"}},"spec":{"runtimeClassName":"kata",
		  "containers":[{"name":"web","image":"ghcr.io/x/web:1.2","command":["/bin/web","--password=hunter2"],
		   "env":[{"name":"DB_PASSWORD","value":"hunter2"}],"resources":{"requests":{"memory":"128Mi"},"limits":{"memory":"256Mi"}}}],
		  "volumes":[{"name":"data","persistentVolumeClaim":{"claimName":"web-data"}},{"name":"cfg","secret":{"secretName":"web-secret"}}]}}}}`),
		KindStatefulSet: items(`{"metadata":{"name":"pg","namespace":"db"},"spec":{"replicas":2,
		  "template":{"metadata":{"labels":{"app":"pg"}},"spec":{"containers":[{"name":"pg","image":"postgres:17"}],
		   "volumes":[{"name":"d0","persistentVolumeClaim":{"claimName":"data-pg-0"}}]}},
		  "volumeClaimTemplates":[{"metadata":{"name":"data"}}]}}`),
		KindCronJob: items(`{"metadata":{"name":"report","namespace":"shop"},"spec":{"schedule":"0 3 * * *","suspend":true,
		  "jobTemplate":{"spec":{"template":{"spec":{"containers":[{"name":"r","image":"ghcr.io/x/report@sha256:aaa"}]}}}}}}`),
		KindService: items(`{"metadata":{"name":"web","namespace":"shop"},"spec":{"selector":{"app":"web"},"type":"ClusterIP","ports":[{"port":80}]}}`,
			`{"metadata":{"name":"orphan","namespace":"shop"},"spec":{"selector":{"app":"gone"}}}`,
			`{"metadata":{"name":"external","namespace":"shop"},"spec":{"type":"ExternalName"}}`),
		KindIngress: items(`{"metadata":{"name":"web","namespace":"shop"},"spec":{"ingressClassName":"traefik",
		  "rules":[{"host":"shop.example.org","http":{"paths":[{"path":"/","backend":{"service":{"name":"web"}}}]}}]}}`),
		KindPVC: items(`{"metadata":{"name":"web-data","namespace":"shop"},"spec":{"storageClassName":"fast","accessModes":["ReadWriteOnce"],
		  "resources":{"requests":{"storage":"1Gi"}}},"status":{"phase":"Bound"}}`),
		KindStorageClass: items(`{"metadata":{"name":"fast"},"provisioner":"example.io/fast","reclaimPolicy":"Retain","parameters":{"secretRef":"x"}}`),
		KindPod: items(`{"metadata":{"name":"web-7d9f-abcde","namespace":"shop","ownerReferences":[{"kind":"ReplicaSet","name":"web-7d9f"}]},
		  "spec":{"containers":[{"name":"web","image":"ghcr.io/x/web:1.2"}]},
		  "status":{"containerStatuses":[{"name":"web","imageID":"ghcr.io/x/web@sha256:bbb"}]}}`,
			`{"metadata":{"name":"debug","namespace":"shop"},"spec":{"containers":[{"name":"d","image":"busybox"}]}}`,
			`{"metadata":{"name":"etcd-node1","namespace":"kube-system","ownerReferences":[{"kind":"Node","name":"node1"}]},
			  "spec":{"containers":[{"name":"etcd","image":"registry.k8s.io/etcd:3.6","resources":{"requests":{"memory":"100Mi"}}}]}}`,
			`{"metadata":{"name":"migrate-x1","namespace":"shop","ownerReferences":[{"kind":"Job","name":"migrate"}]},
			  "spec":{"containers":[{"name":"m","image":"ghcr.io/x/web:1.2"}]},
			  "status":{"containerStatuses":[{"name":"m","imageID":"ghcr.io/x/web@sha256:bbb"}]}}`),
		KindArgoApp: items(`{"metadata":{"name":"shop","namespace":"argocd"},"spec":{"project":"default",
		  "source":{"repoURL":"https://git.example.org/shop-deploy","path":".","targetRevision":"main"},"destination":{"namespace":"shop"}},
		  "status":{"sync":{"status":"Synced"},"health":{"status":"Healthy"}}}`,
			// Annotation tracking (no label): the app's own resource list names what it deploys.
			`{"metadata":{"name":"databases","namespace":"argocd"},"spec":{"project":"default",
		  "source":{"repoURL":"https://git.example.org/db-deploy","path":"pg"},"destination":{"namespace":"db"}},
		  "status":{"resources":[{"group":"apps","kind":"StatefulSet","namespace":"db","name":"pg"},
		   {"group":"apps","kind":"StatefulSet","namespace":"db","name":"absent"},{"kind":"Service","namespace":"db","name":"pg"}]}}`),
	}
}

func find(r Result, id string) *Entity {
	for i := range r.Entities {
		if r.Entities[i].ID == id {
			return &r.Entities[i]
		}
	}
	return nil
}

func hasRel(r Result, from, rel, to, status string) bool {
	return slices.ContainsFunc(r.Relations, func(x Relation) bool {
		return x.From == from && x.Rel == rel && x.To == to && x.Status == status
	})
}

func TestNormalizeRelations(t *testing.T) {
	r, err := Normalize(fixture())
	if err != nil {
		t.Fatal(err)
	}
	web := WorkloadID("shop", "Deployment", "web")
	for _, c := range []struct{ from, rel, to, status string }{
		{web, "in", NamespaceID("shop"), Observed},
		{web, "runs", ImageID("ghcr.io/x/web:1.2"), Observed},
		{web, "mounts", PVCID("shop", "web-data"), Observed},
		{ServiceID("shop", "web"), "selects", web, Inferred},
		{"ingress/shop/web", "routes", ServiceID("shop", "web"), Observed},
		{PVCID("shop", "web-data"), "uses", StorageClassID("fast"), Observed},
		{ArgoAppID("argocd", "shop"), "deploys", NamespaceID("shop"), Observed},
		{ArgoAppID("argocd", "shop"), "deploys", web, Observed},
		{ArgoAppID("argocd", "shop"), "source", RepoID("https://git.example.org/shop-deploy"), Observed},
		{ArgoAppID("argocd", "databases"), "deploys", WorkloadID("db", "StatefulSet", "pg"), Observed},
		{WorkloadID("db", "StatefulSet", "pg"), "mounts", PVCID("db", "data-pg-0"), Observed}, // read beats inferred
		{WorkloadID("db", "StatefulSet", "pg"), "mounts", PVCID("db", "data-pg-1"), Inferred},
		{WorkloadID("shop", "CronJob", "report"), "runs", ImageID("ghcr.io/x/report@sha256:aaa"), Observed},
	} {
		if !hasRel(r, c.from, c.rel, c.to, c.status) {
			t.Errorf("missing %s %s %s (%s)", c.from, c.rel, c.to, c.status)
		}
	}
	w := find(r, web)
	if w == nil || w.Attrs["replicas"] != 2 || w.Attrs["runtime_class"] != "kata" || w.Status != Observed {
		t.Fatalf("workload: %+v", w)
	}
	if img := find(r, ImageID("ghcr.io/x/web:1.2")); img == nil || img.Attrs["running_digest"] != "sha256:bbb" {
		t.Fatalf("running digest from the pod: %+v", img)
	}
	if cj := find(r, WorkloadID("shop", "CronJob", "report")); cj.Attrs["schedule"] != "0 3 * * *" || cj.Attrs["suspended"] != true {
		t.Fatalf("cronjob: %+v", cj)
	}
	// Unknowns are reported, not attributed or managed.
	want := []string{"pod shop/debug: no known workload owns it", "pod shop/migrate-x1: a one-off Job (migrate), no CronJob",
		"service shop/orphan: selects no known workload"}
	// The node's own control plane runs as static pods: workloads too.
	etcd := find(r, WorkloadID("kube-system", "StaticPod", "etcd-node1"))
	if etcd == nil || !hasRel(r, etcd.ID, "runs", ImageID("registry.k8s.io/etcd:3.6"), Observed) {
		t.Fatalf("static pod: %+v", etcd)
	}
	if !reflect.DeepEqual(r.Unknown, want) {
		t.Fatalf("unknown: %q", r.Unknown)
	}
	if hasRel(r, ArgoAppID("argocd", "databases"), "deploys", WorkloadID("db", "StatefulSet", "absent"), Observed) {
		t.Fatal("an app's resource list invented a workload the cluster doesn't have")
	}
	if hasRel(r, ServiceID("shop", "external"), "selects", web, Inferred) {
		t.Fatal("a selector-less service selected a workload")
	}
}

// Only the projection leaves: no env values, commands, annotations, Secret
// names or StorageClass parameters.
func TestNormalizeProjection(t *testing.T) {
	r, err := Normalize(fixture())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(r)
	for _, s := range []string{"hunter2", "DB_PASSWORD", "web-secret", "secret-note", "secretRef", "--password"} {
		if strings.Contains(string(b), s) {
			t.Errorf("%q leaked into the inventory", s)
		}
	}
}

// The same lists give the same inventory, in the same order.
func TestNormalizeDeterministic(t *testing.T) {
	a, _ := Normalize(fixture())
	for range 5 {
		b, _ := Normalize(fixture())
		if !reflect.DeepEqual(a, b) {
			t.Fatal("two runs differ")
		}
	}
}

// A kind not collected claims nothing; a malformed list is an error, not a
// partial inventory.
func TestNormalizePartialAndMalformed(t *testing.T) {
	r, err := Normalize(map[string]json.RawMessage{KindNamespace: items(`{"metadata":{"name":"a"}}`)})
	if err != nil || len(r.Entities) != 1 || len(r.Relations) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := Normalize(map[string]json.RawMessage{KindService: json.RawMessage(`{"items":[{"metadata":5}]}`)}); err == nil {
		t.Fatal("malformed list accepted")
	}
}
