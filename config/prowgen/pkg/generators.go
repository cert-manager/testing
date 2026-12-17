// +skip_license_check
/*
Copyright 2022 The cert-manager Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package pkg

import (
	"fmt"
	"math"
	"strings"
)

// memoryResources returns a CPU request plus a memory request and a memory
// limit of the same size. With the limit, a job that outgrows its request is
// OOM-killed in its own cgroup and Prow reports that against the job. Without
// it the node runs out of memory, goes NotReady, and every job on it fails
// with "Pod got deleted unexpectedly", which Prow does not retry.
//
// Size memory from the measured peak RSS of the job plus about 25% headroom;
// see https://github.com/cert-manager/testing/issues/1240 for the numbers.
func memoryResources(cpuRequest, memory string) ContainerResources {
	return ContainerResources{
		Requests: ContainerResourceRequest{
			CPU:    cpuRequest,
			Memory: memory,
		},
		Limits: &ContainerResourceLimits{
			Memory: memory,
		},
	}
}

// MakeTest generates a test which runs unit and integration tests
func MakeTest(ctx *ProwContext) *Job {
	job := jobTemplate(
		"make-test",
		"Runs unit and integration tests",
		addLocalCacheLabel,
		addGoCacheLabel,
		addMaxConcurrency(8),
	)

	makeJobs, cpuRequest := calculateMakeConcurrency("2000m")

	job.Spec.Containers = []Container{
		{
			Image: ctx.Image,
			Args: []string{
				"runner",
				"make",
				makeJobs,
				"vendor-go",
				"test-ci",
			},
			Resources: memoryResources(cpuRequest, "7Gi"),
		},
	}

	return job
}

// MakeVerify generates a test which runs linting and verification targets
func MakeVerify(ctx *ProwContext) *Job {
	job := jobTemplate(
		"make-verify",
		"Runs linting and verification targets",
		addLocalCacheLabel,
		addGoCacheLabel,
		addMaxConcurrency(8),
	)

	makeJobs, cpuRequest := calculateMakeConcurrency("2000m")

	job.Spec.Containers = []Container{
		{
			Image: ctx.Image,
			Args: []string{
				"runner",
				"make",
				makeJobs,
				"vendor-go",
				"ci-presubmit",
			},
			// golangci-lint and the Go compiler size their parallelism to the
			// node's CPUs, not the CPU request, so GOMAXPROCS caps the workers.
			// GOMEMLIMIT is a soft target that makes each Go process collect
			// garbage more aggressively as its heap nears 7 GiB; in a local
			// run it brought the job's peak down to 7.0 GiB. For the
			// measurements, see
			// https://github.com/cert-manager/testing/issues/1240#issuecomment-7777874677
			Env: []EnvVar{
				{Name: "GOMAXPROCS", Value: "4"},
				{Name: "GOMEMLIMIT", Value: "7GiB"},
			},
			Resources: memoryResources(cpuRequest, "10Gi"),
		},
	}

	return job
}

// LicenseTest generates a test which validates the LICENSES file. Since the verify-licenses make target
// depends on external services for license checking, running it on every PR would introduce the possibilities
// for flakes if, say, a vanity import site such as gopkg.in was down.
// We special case the license test so it only runs when go.mod has changed.
func LicenseTest(ctx *ProwContext) *Job {
	job := jobTemplate(
		"license",
		"Verifies LICENSES are up to date; only needs to be run if go.mod has changed",
		addLocalCacheLabel,
		addGoCacheLabel,
		addMaxConcurrency(8),
	)

	job.Spec.Containers = []Container{
		{
			Image: ctx.Image,
			Args: []string{
				"runner",
				"make",
				"vendor-go",
				"verify-licenses",
			},
			Resources: memoryResources("1", "4Gi"),
		},
	}

	return job
}

// E2ETest generates a test which runs end-to-end tests with feature gates enabled. This
// is run inside a container and requires additional permissions.
func E2ETest(ctx *ProwContext, k8sVersion string, cpuRequest, memoryRequest string) *Job {
	// we don't want to use dots in names, so replace with dashes
	nameVersion := strings.ReplaceAll(k8sVersion, ".", "-")

	desc := fmt.Sprintf("Runs the end-to-end test suite against a Kubernetes v%s cluster", k8sVersion)

	job := jobTemplate(
		"e2e-v"+nameVersion,
		desc,
		addDindLabel,
		addLocalCacheLabel,
		addGoCacheLabel,
		addStandardE2ELabels(k8sVersion),
		addRetryFlakesLabel,
		addMaxConcurrency(4),
	)

	makeJobs, cpuRequest := calculateMakeConcurrency(cpuRequest)

	k8sVersionArg := fmt.Sprintf("K8S_VERSION=%s", k8sVersion)

	job.Spec.Containers = []Container{
		{
			Image: ctx.Image,
			Args: []string{
				"runner",
				"make",
				makeJobs,
				"vendor-go",
				"e2e-ci",
				k8sVersionArg,
			},
			// No memory limit: with a limit of 9Gi or 10Gi, every e2e job was
			// OOM-killed while it built and loaded images. Those limits came
			// from container_memory_rss, which leaves out memory that a limit
			// counts. Set a limit once the jobs have been measured by
			// container_memory_working_set_bytes. See
			// https://github.com/cert-manager/testing/issues/1240
			Resources: ContainerResources{
				Requests: ContainerResourceRequest{
					CPU:    cpuRequest,
					Memory: memoryRequest,
				},
			},
			SecurityContext: &SecurityContext{
				Privileged: true,
				Capabilities: &SecurityContextCapabilities{
					Add: []string{"SYS_ADMIN"},
				},
			},
		},
	}

	return job
}

// E2ETestVenafiBoth generates a test which runs end-to-end tests focusing on
// both Venafi TPP and Venafi Cloud.
// This runs inside a container and so requires additional permissions.
func E2ETestVenafiBoth(ctx *ProwContext, k8sVersion string, cpuRequest, memoryRequest string) *Job {
	job := E2ETest(ctx, k8sVersion, cpuRequest, memoryRequest)

	job.Name = job.Name + "-issuers-venafi"
	job.Annotations["description"] = "Runs Venafi (VaaS, TPP, and NGTS) e2e tests"

	job.Labels = make(map[string]string)

	addDindLabel(job)
	addLocalCacheLabel(job)
	addGoCacheLabel(job)
	addRetryFlakesLabel(job)
	addVenafiBothLabels(job)

	return job
}

// E2ETestFeatureGatesDisabled generates a test which runs e2e tests with feature gates disabled
func E2ETestFeatureGatesDisabled(ctx *ProwContext, k8sVersion string, cpuRequest, memoryRequest string) *Job {
	job := E2ETest(ctx, k8sVersion, cpuRequest, memoryRequest)

	job.Name = job.Name + "-feature-gates-disabled"
	job.Annotations["description"] = "Runs the E2E tests with all feature gates disabled"

	job.Labels = make(map[string]string)

	addDindLabel(job)
	addDisableFeatureGatesLabel(job)
	addGinkgoSkipDefaultLabel(job)
	addLocalCacheLabel(job)
	addGoCacheLabel(job)
	addRetryFlakesLabel(job)

	return job
}

// E2ETestWithBestPracticeInstall generates a test which runs e2e tests
// with cert-manager installed in accordance with
// https://cert-manager.io/docs/installation/best-practice/
func E2ETestWithBestPracticeInstall(ctx *ProwContext, k8sVersion string, cpuRequest, memoryRequest string) *Job {
	job := E2ETest(ctx, k8sVersion, cpuRequest, memoryRequest)

	job.Name = job.Name + "-bestpractice-install"
	job.Annotations["description"] = "Runs the E2E tests with cert-manager installed in accordance with https://cert-manager.io/docs/installation/best-practice/"

	job.Labels = make(map[string]string)

	addDindLabel(job)
	addDisableFeatureGatesLabel(job)
	addGinkgoSkipDefaultLabel(job)
	addLocalCacheLabel(job)
	addGoCacheLabel(job)
	addRetryFlakesLabel(job)
	addBestPracticeInstallLabel(job)

	return job
}

// E2ETestExternalIssuers generates a test which runs the end-to-end tests with
// the external issuers which the cert-manager Helm chart can install in place
// of the issuers that are built in to cert-manager.
func E2ETestExternalIssuers(ctx *ProwContext, k8sVersion string, cpuRequest, memoryRequest string) *Job {
	job := E2ETest(ctx, k8sVersion, cpuRequest, memoryRequest)

	job.Name = job.Name + "-external-issuers"
	job.Annotations["description"] = "Runs the E2E tests with the external issuers installed by the cert-manager Helm chart"

	// Each variable turns on one external issuer in the cert-manager E2E setup.
	job.Spec.Containers[0].Args = append(job.Spec.Containers[0].Args, "E2E_SETUP_OPTION_EXTERNAL_VAULT_ISSUER=true")

	return job
}

// UpgradeTest generates a test which tests an upgrade from the latest released version
// of cert-manager to the version specified by the test ref / branch. This test runs
// inside a container and so requires additional privileges.
func UpgradeTest(ctx *ProwContext, k8sVersion string) *Job {
	nameVersion := strings.ReplaceAll(k8sVersion, ".", "-")

	job := jobTemplate(
		"e2e-v"+nameVersion+"-upgrade",
		"Runs cert-manager upgrade from latest published release",
		addDindLabel,
		addLocalCacheLabel,
		addGoCacheLabel,
		addMaxConcurrency(4),
	)

	k8sVersionArg := fmt.Sprintf("K8S_VERSION=%s", k8sVersion)

	job.Spec.Containers = []Container{
		{
			Image: ctx.Image,
			Args: []string{
				"runner",
				"make",
				k8sVersionArg,
				"vendor-go",
				"test-upgrade",
			},
			Resources: memoryResources("3500m", "6Gi"),
			SecurityContext: &SecurityContext{
				Privileged: true,
				Capabilities: &SecurityContextCapabilities{
					Add: []string{"SYS_ADMIN"},
				},
			},
		},
	}

	return job
}

// TrivyTest generates a test which runs a Trivy scan of a built container image which matches the given name.
// Note that there's also a "make trivy-scan-all" target, but this will fail as soon as one of its dependencies fails,
// so e.g. if there's a vuln in the "controller" container we might never scan "ctl" container.
// Instead, we generate a test for each container so it's obvious which ones have failures and it's easier to get results
// for each container
// periodicity is the number of hours between runs of this job; this is used to calculate when the job should be considered stale
func TrivyTest(ctx *ProwContext, containerName string, periodicity int) *Job {
	containerName = strings.ToLower(containerName)

	stale := math.Round(float64(periodicity) * 1.5)

	job := jobTemplate(
		fmt.Sprintf("trivy-test-%s", containerName),
		fmt.Sprintf("Runs a Trivy scan against the %s container", containerName),
		addLocalCacheLabel,
		addGoCacheLabel,
		addDindLabel,
		addTrivyLabel,
		addMaxConcurrency(2),
		// Need to ensure that trivy tests send a failure email as soon as they fail since
		// they tend to be run relatively infrequently and a failure is important to address
		addTestGridCustomFailuresToAlert(1),
		// Trivy tests are quite binary - either the scan passes or fails.
		// Having a fixed test report as "flaky" isn't helpful, so set "num columns recent" to 1
		// so that the test should report as either passing or failing but not flaky.
		addTestGridNumColumnsRecent(1),
		// Ask TestGrid to alert us if the job hasn't run in the last 36 hours. Sets
		// an upper limit on how regularly the job can be scheduled.
		addTestGridStaleResultsAlert(int(stale)),
	)

	makeJobs, cpuRequest := calculateMakeConcurrency("1000m")

	job.Spec.Containers = []Container{
		{
			Image: ctx.Image,
			Args: []string{
				"runner",
				"make",
				makeJobs,
				"vendor-go",
				fmt.Sprintf("trivy-scan-%s", containerName),
			},
			Resources: memoryResources(cpuRequest, "3Gi"),
			SecurityContext: &SecurityContext{
				Privileged: true,
			},
		},
	}

	return job
}
