#!/usr/bin/env python3
"""Writes the manifests of the second set to stdout, as JSON lists kubectl reads."""
import json

OK = "mkdir -p /w; echo ok >/w/index.html; echo started; exec httpd -f -p 8080 -h /w"
out, seen = [], set()


def ns(n):
    if n not in seen:
        seen.add(n)
        out.insert(0, {"apiVersion": "v1", "kind": "Namespace", "metadata": {"name": n}})


def add(n, kind, name, spec=None, api="v1", **top):
    ns(n)
    o = {"apiVersion": api, "kind": kind, "metadata": {"name": name, "namespace": n}, **top}
    if spec is not None:
        o["spec"] = spec
    out.append(o)


def ctr(cmd=OK, **kw):
    return {"name": "app", "image": "busybox:1.36", "command": ["sh", "-c", cmd], **kw}


def workload(n, name, c=None, kind="Deployment", replicas=1, pod=None, **spec):
    lab = {"app": name}
    s = {"replicas": replicas, "selector": {"matchLabels": lab},
         "template": {"metadata": {"labels": lab}, "spec": {"terminationGracePeriodSeconds": 1, "containers": c or [ctr()], **(pod or {})}}, **spec}
    add(n, kind, name, s, api="apps/v1")


def svc(n, name, port=80, target=8080):
    add(n, "Service", name, {"selector": {"app": name}, "ports": [{"port": port, "targetPort": target}]})


READY = {"httpGet": {"path": "/", "port": 8080}, "periodSeconds": 3}

workload("c-zone", "ranker", pod={"affinity": {"nodeAffinity": {"requiredDuringSchedulingIgnoredDuringExecution": {"nodeSelectorTerms": [
    {"matchExpressions": [{"key": "topology.kubernetes.io/zone", "operator": "In", "values": ["eu-central-1c"]}]}]}}}})
workload("c-gated", "batcher", pod={"schedulingGates": [{"name": "example.com/quota-check"}]})
workload("c-sum", "encoder", [ctr(resources={"requests": {"cpu": "10"}}), {**ctr("sleep 36000"), "name": "side", "resources": {"requests": {"cpu": "10"}}}])
workload("c-spread", "cache", replicas=2, pod={"affinity": {"podAntiAffinity": {"requiredDuringSchedulingIgnoredDuringExecution": [
    {"labelSelector": {"matchLabels": {"app": "cache"}}, "topologyKey": "kubernetes.io/hostname"}]}}})
workload("c-json", "sync", [ctr('echo \'{"level":"error","msg":"secrets \\"tls\\" is forbidden: User \\"system:serviceaccount:c-json:default\\" cannot watch resource \\"ingresses\\" in API group \\"networking.k8s.io\\" at the cluster scope"}\'; sleep 36000',
                                readinessProbe=READY)])
workload("c-pausedok", "front")
workload("c-pdbok", "single")
add("c-pdbok", "PodDisruptionBudget", "single", {"minAvailable": 1, "selector": {"matchLabels": {"app": "single"}}}, api="policy/v1")
crd = lambda group, kind, plural: out.append({"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "metadata": {"name": f"{plural}.{group}"},
    "spec": {"group": group, "scope": "Namespaced", "names": {"kind": kind, "plural": plural, "singular": kind.lower()},
             "versions": [{"name": "v1", "served": True, "storage": True, "subresources": {"status": {}},
                           "schema": {"openAPIV3Schema": {"type": "object", "x-kubernetes-preserve-unknown-fields": True}}}]}})
crd("cert-manager.io", "Certificate", "certificates")
crd("cache.example.org", "Redis", "redises")
workload("c-trap", "profile", [ctr("echo 'Traceback (most recent call last):'; echo '  File \"/app/main.py\", line 12, in <module>'; echo \"KeyError: 'DATABASE_URL'\"; exit 1",
                                   env=[{"name": "CACHE_HOST", "value": "redis:6379"}])])
workload("c-trap", "redis")
svc("c-trap", "redis", 6379)
workload("c-liveness", "ledger", [ctr("echo 'Starting LedgerApplication'; for i in $(seq 1 40); do echo \"replaying journal segment $i of 40\"; sleep 3; done; " + OK,
                                      livenessProbe={"httpGet": {"path": "/", "port": 8080}, "initialDelaySeconds": 5, "periodSeconds": 5, "failureThreshold": 3})])
workload("c-off", "search-index", replicas=0)
svc("c-off", "search-index", 9200)
workload("c-off", "shop", [ctr("echo shop up; sleep 36000", readinessProbe={"exec": {"command": ["sh", "-c", "wget -q -T 2 -O- http://search-index:9200/_health"]}, "periodSeconds": 5, "timeoutSeconds": 4})])
workload("c-tls", "edge", [ctr(volumeMounts=[{"name": "tls", "mountPath": "/tls"}])], pod={"volumes": [{"name": "tls", "secret": {"secretName": "edge-tls"}}]})
workload("c-envport", "worker", [ctr("echo connecting to queue-broker:5673; sleep 2; echo 'dial tcp 10.96.0.9:5673: i/o timeout'; exit 1", env=[{"name": "BROKER_ADDR", "value": "queue-broker:5673"}])])
workload("c-envport", "queue-broker")
svc("c-envport", "queue-broker", 5672)
add("c-quota", "ResourceQuota", "team", {"hard": {"requests.cpu": "150m"}})
workload("c-quota", "portal", [ctr(resources={"requests": {"cpu": "100m"}})])
add("c-suspended", "Job", "reindex", {"suspend": True, "template": {"spec": {"restartPolicy": "Never", "containers": [ctr("echo done")]}}}, api="batch/v1")
out.append({"apiVersion": "admissionregistration.k8s.io/v1", "kind": "ValidatingAdmissionPolicy", "metadata": {"name": "require-owner"},
            "spec": {"failurePolicy": "Fail", "matchConstraints": {"resourceRules": [{"apiGroups": [""], "apiVersions": ["v1"], "operations": ["CREATE"], "resources": ["pods"]}]},
                     "validations": [{"expression": "has(object.metadata.labels) && 'owner' in object.metadata.labels", "message": "every pod needs the label owner"}]}})
out.append({"apiVersion": "admissionregistration.k8s.io/v1", "kind": "ValidatingAdmissionPolicyBinding", "metadata": {"name": "require-owner"},
            "spec": {"policyName": "require-owner", "validationActions": ["Deny"], "matchResources": {"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "c-policy"}}}}})
ns("c-policy")
workload("c-gate", "checkout", pod={"readinessGates": [{"conditionType": "target-health.example.com/checkout"}]})
workload("c-nogpu", "tagger", [ctr("echo loading model; sleep 2; echo 'RuntimeError: No CUDA GPUs are available'; exit 1")])
workload("c-tf", "forecast", [ctr("echo 'Created device /job:localhost/replica:0/task:0/device:GPU:0 with 14000 MB memory'; sleep 2; echo 'RESOURCE_EXHAUSTED: Out of memory while trying to allocate 4831838208 bytes.'; exit 1")])
workload("c-cudaok", "render", [ctr("echo 'torch.cuda.OutOfMemoryError: CUDA out of memory. Retrying with batch size 8'; " + OK, readinessProbe=READY)])
workload("c-hpaoff", "nightly", [ctr(resources={"requests": {"cpu": "10m"}})], replicas=0)
add("c-hpaoff", "HorizontalPodAutoscaler", "nightly", {"scaleTargetRef": {"apiVersion": "apps/v1", "kind": "Deployment", "name": "nightly"}, "minReplicas": 1, "maxReplicas": 3,
    "metrics": [{"type": "Resource", "resource": {"name": "cpu", "target": {"type": "Utilization", "averageUtilization": 70}}}]}, api="autoscaling/v2")
workload("c-surge", "orders-api", [ctr(readinessProbe=READY)], replicas=2)

print(json.dumps({"apiVersion": "v1", "kind": "List", "items": out}))
