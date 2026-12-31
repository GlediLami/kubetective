package recommend

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/GlediLami/kubetective/internal/model"
	"github.com/GlediLami/kubetective/pkg/api"
)

var (
	claimRE     = regexp.MustCompile(`is the PersistentVolumeClaim (\S+)`)
	classNameRE = regexp.MustCompile(`its StorageClass (\S+) `)
	dirRE       = regexp.MustCompile(`is the \S+ volume (\S+),`)
)

// diskFull says how to get space back. A claim is only enlarged where its storage
// class allows it.
func diskFull(res *api.InvestigationResult, at model.ResourceRef, labels map[string]string) string {
	if m := claimRE.FindStringSubmatch(labels["claim"]); m != nil {
		free := "delete what is not needed in PersistentVolumeClaim " + m[1]
		if c := classNameRE.FindStringSubmatch(labels["growable"]); c != nil {
			return fmt.Sprintf("%s, or raise its spec.resources.requests.storage. StorageClass %s allows that", free, c[1])
		} else if c := classNameRE.FindStringSubmatch(labels["fixedsize"]); c != nil {
			return fmt.Sprintf("%s, or move the data to a larger claim. This one cannot grow, because StorageClass %s does not allow it (allowVolumeExpansion)", free, c[1])
		}
		return free + ". Whether it can grow is in allowVolumeExpansion of its StorageClass: kubectl get storageclass"
	}
	dir := dirRE.FindStringSubmatch(labels["memorydir"])
	switch {
	case dir != nil && strings.Contains(labels["memorydir"], "no sizeLimit"):
		return fmt.Sprintf("make the application write less to volume %s, or give the pod more memory. What is in it counts as memory of the pod", dir[1])
	case dir != nil:
		return fmt.Sprintf("raise the sizeLimit of volume %s, or make the application write less. What is in it counts as memory of the pod", dir[1])
	case labels["shm"] != "":
		return "mount an emptyDir with medium Memory and a sizeLimit at /dev/shm, or make the application use less shared memory"
	case labels["dbquota"] != "":
		return "compact and defragment etcd, and then disarm its alarm (etcdctl alarm disarm). A larger disk does not help. The limit is --quota-backend-bytes"
	case labels["watches"] != "":
		return "raise fs.inotify.max_user_watches and max_user_instances on the node, or make the program watch fewer files"
	case labels["elsewhere"] != "":
		return "look at the volume of the database server, not at this pod: kubetective scan"
	case labels["nodedir"] != "", labels["rootfs"] != "", labels["node"] != "":
		n := nodeOf(res, at)
		what := "find what fills the disk of the node, and move it or add space"
		if safeRE.MatchString(n) {
			what = "find what fills the disk of node " + n + ", and move it or add space"
		}
		if labels["rootfs"] != "" {
			what += ". Data that has to stay belongs on a PersistentVolumeClaim"
		}
		return strings.TrimSpace(what) + closer(res, n)
	}
	return "find out which path the application writes to, and free space there"
}
