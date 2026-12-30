package alert

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// The labels are the ones that the public rules leave on an alert: node-mixin and
// kubernetes-mixin, with the scrape settings of kube-prometheus (the instance is the
// name of the node) and of the chart kube-prometheus-stack (it is an address).
const (
	fromChart  = `"container":"node-exporter","endpoint":"http-metrics","instance":"10.0.1.7:9100","job":"node-exporter","namespace":"monitoring","pod":"kps-prometheus-node-exporter-x7k2p","prometheus":"monitoring/kps-prometheus","service":"kps-prometheus-node-exporter"`
	fromKubeP  = `"container":"kube-rbac-proxy","endpoint":"https","instance":"worker-1","job":"node-exporter","namespace":"monitoring","pod":"node-exporter-x7k2p","prometheus":"monitoring/k8s"`
	disk       = `,"device":"/dev/sda1","fstype":"ext4","mountpoint":"/","severity":"warning"`
	ofKubelet  = `"endpoint":"https-metrics","instance":"10.0.1.7:10250","job":"kubelet","metrics_path":"/metrics","namespace":"kube-system","prometheus":"monitoring/kps-prometheus","service":"kps-kubelet"`
	ofCadvisor = `"container":"app","endpoint":"https-metrics","instance":"10.0.1.7:10250","job":"kubelet","metrics_path":"/metrics/cadvisor","namespace":"prod","node":"worker-1","pod":"api-1"`
)

func TestAlertsOfTheNodeExporter(t *testing.T) {
	chart := Host{Instance: "10.0.1.7", Namespace: "monitoring", Pod: "kps-prometheus-node-exporter-x7k2p"}
	kubeP := Host{Instance: "worker-1", Namespace: "monitoring", Pod: "node-exporter-x7k2p"}
	for name, c := range map[string]struct {
		labels, target string
		host           Host
	}{
		"NodeFilesystemSpaceFillingUp":       {fromChart + disk, "node/10.0.1.7", chart},
		"NodeFilesystemAlmostOutOfSpace":     {fromKubeP + disk, "node/worker-1", kubeP},
		"NodeFilesystemAlmostOutOfFiles":     {fromChart + disk, "node/10.0.1.7", chart},
		"NodeNetworkReceiveErrs":             {fromChart + `,"device":"eth0"`, "node/10.0.1.7", chart},
		"NodeNetworkInterfaceFlapping":       {fromChart + `,"device":"eth0"`, "node/10.0.1.7", chart},
		"NodeMemoryHighUtilization":          {fromChart, "node/10.0.1.7", chart},
		"NodeMemoryMajorPagesFaults":         {fromKubeP, "node/worker-1", kubeP},
		"NodeClockSkewDetected":              {fromChart, "node/10.0.1.7", chart},
		"NodeClockNotSynchronising":          {fromChart, "node/10.0.1.7", chart},
		"NodeRAIDDegraded":                   {fromChart + `,"device":"md0"`, "node/10.0.1.7", chart},
		"NodeSystemdServiceFailed":           {fromChart + `,"name":"kubelet.service","state":"failed","type":"notify"`, "node/10.0.1.7", chart},
		"NodeCPUHighUsage":                   {fromChart, "node/10.0.1.7", chart},
		"NodeDiskIOSaturation":               {fromChart + `,"device":"sda"`, "node/10.0.1.7", chart},
		"NodeHighNumberConntrackEntriesUsed": {fromChart, "node/10.0.1.7", chart},
		// With the label node of the chart setting attachMetadata, or with nodename from
		// node_uname_info.
		"NodeFileDescriptorLimit": {fromChart + `,"node":"worker-1"`, "node/worker-1", Host{}},
		"NodeSystemSaturation":    {fromChart + `,"nodename":"Worker-1"`, "node/10.0.1.7", Host{"10.0.1.7", "worker-1", chart.Namespace, chart.Pod}},
		// A rule that aggregates keeps only the instance.
		"NodeFilesystemFilesFillingUp":       {`"instance":"[fd00::7]:9100"`, "node/fd00::7", Host{Instance: "fd00::7"}},
		"HostOutOfMemory":                    {fromChart, "node/10.0.1.7", chart},
		"HostOutOfDiskSpace":                 {`"instance":"localhost:9100","job":"node_exporter","namespace":"m","pod":"ne-1"`, "node/ne-1", Host{Namespace: "m", Pod: "ne-1"}},
		"KubeletClientCertificateExpiration": {ofKubelet, "node/10.0.1.7", Host{Instance: "10.0.1.7"}},
		"KubeletInstanceUnreachable":         {ofKubelet + `,"node":"worker-1"`, "node/worker-1", Host{}},
		"KubeletPodStartUpLatencyHigh":       {`"instance":"10.0.1.7:10250","node":"worker-1","severity":"warning"`, "node/worker-1", Host{}},
		"KubeletPlegDurationHigh":            {`"instance":"10.0.1.7:10250","node":"worker-1","quantile":"0.99"`, "node/worker-1", Host{}},
		"KubeNodeEviction":                   {`"eviction_signal":"memory.available","instance":"10.0.1.7:10250","node":"worker-1","severity":"info"`, "node/worker-1", Host{}},
		"KubeNodeReadinessFlapping":          {`"node":"worker-1","severity":"warning"`, "node/worker-1", Host{}},
		"KubeNodePressure":                   {`"condition":"DiskPressure","container":"kube-state-metrics","endpoint":"http","instance":"10.244.1.9:8080","job":"kube-state-metrics","namespace":"monitoring","node":"worker-1","pod":"kps-kube-state-metrics-7d-x","service":"kps-kube-state-metrics","status":"true"`, "node/worker-1", Host{}},

		// These are not about the machine.
		"KubePodCrashLooping":       {`"container":"node-exporter","job":"kube-state-metrics","namespace":"monitoring","pod":"node-exporter-x7k2p","reason":"CrashLoopBackOff"`, "pod/monitoring/node-exporter-x7k2p", Host{}},
		"KubeDaemonSetRolloutStuck": {`"daemonset":"node-exporter","job":"kube-state-metrics","namespace":"monitoring"`, "daemonset/monitoring/node-exporter", Host{}},
		"TargetDown":                {`"job":"node-exporter","namespace":"monitoring","service":"node-exporter"`, "namespace/monitoring", Host{}},
		"NodeApiDown":               {`"instance":"10.244.1.9:3000","job":"node-api","namespace":"prod","pod":"node-api-1"`, "pod/prod/node-api-1", Host{}},
		"CPUThrottlingHigh":         {ofCadvisor, "pod/prod/api-1", Host{}},
		"KubeletVolumeFull":         {`"job":"kubelet","namespace":"prod","node":"worker-1","persistentvolumeclaim":"data"`, "namespace/prod", Host{}},
		"BackupFailed":              {`"exported_pod":"backup-1","exported_namespace":"prod",` + fromChart, "pod/prod/backup-1", Host{}},
	} {
		for _, kind := range []Kind{Alertmanager, Grafana} {
			p, err := Parse(kind, []byte(`{"title":"x","state":"alerting","alerts":[{"status":"firing","labels":{"alertname":"`+name+`",`+c.labels+`}}]}`))
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			if p.Target.String() != c.target || p.Alerts[0].Host != c.host {
				t.Errorf("%s: %s %+v, want %s %+v", name, p.Target, p.Alerts[0].Host, c.target, c.host)
			}
		}
	}
}

// An alert that names no node leads nowhere, and not to whoever reported it.
func TestNodeAlertsWithoutANode(t *testing.T) {
	for name, c := range map[string]struct{ labels, want string }{
		"KubeletDown":               {`"cluster":"eu","severity":"critical"`, "kubelets of the whole cluster"},
		"KubeNodeNotReady":          {`"instance":"10.244.1.9:8080","job":"kube-state-metrics","namespace":"monitoring","pod":"kube-state-metrics-1"`, "no label says which one"},
		"NodeClockSkewDetected":     {`"instance":"localhost:9100"`, "no label says which one"},
		"NodeMemoryHighUtilization": {`"severity":"warning"`, "no label says which one"},
	} {
		for _, kind := range []Kind{Alertmanager, Grafana} {
			// The title of Grafana has words that look like names.
			_, err := Parse(kind, []byte(`{"title":"worker-9 pod/api-1","state":"alerting","alerts":[{"status":"firing","labels":{"alertname":"`+name+`",`+c.labels+`}}]}`))
			if !errors.Is(err, ErrNoTarget) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	// Next to another alert it stays, with the reason.
	p, err := Parse(Alertmanager, []byte(`{"alerts":[{"labels":{"alertname":"KubeletDown"}},{"labels":{"alertname":"KubePodNotReady","namespace":"prod","pod":"api-1"}}]}`))
	if err != nil || p.Target.String() != "pod/prod/api-1" || len(p.Unplaced()) != 1 {
		t.Errorf("%+v %v", p, err)
	}
}

// Payloads without a list of alerts have the same labels.
func TestExporterInOtherPayloads(t *testing.T) {
	var labels map[string]any
	if err := json.Unmarshal([]byte("{"+fromChart+disk+"}"), &labels); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(labels)
	for kind, body := range map[Kind]string{
		Grafana:   `{"title":"Disk full","state":"alerting","evalMatches":[{"tags":` + string(b) + `}]}`,
		PagerDuty: `{"event":{"id":"1","data":{"details":` + string(b) + `}}}`,
	} {
		p, err := Parse(kind, []byte(body))
		if err != nil || p.Target.String() != "node/10.0.1.7" || len(p.Alerts) != 1 || p.Alerts[0].Host.Pod == "" {
			t.Errorf("%s: %+v %v", kind, p, err)
		}
	}
}
