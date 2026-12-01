//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	"github.com/misarescu/frankie/internal/domain"
	"github.com/misarescu/frankie/internal/images"
	"github.com/misarescu/frankie/internal/sandbox"
)

// M15 (D164): an agent step across repositories runs in one image built from
// every member's toolchain. Two repositories pin different jq versions; each
// checkout in the pod gets its own, because mise resolves a tool from the
// mise.toml of the directory it runs in.
var _ = Describe("Combined toolchain images", Ordered, Label("toolchain"), func() {
	const (
		repoA, repoB = "e2e/combined-a", "e2e/combined-b"
		tomlB        = "[tools]\njq = \"1.8.0\"\n"
	)
	var (
		ensurer  images.Ensurer
		tomlA    string
		combined images.Combined
		first    images.Image
	)

	BeforeAll(func() {
		httpClient, err := rest.HTTPClientFor(restConfig)
		Expect(err).NotTo(HaveOccurred())
		ensurer = images.Ensurer{
			Registry: images.HTTPRegistry{
				BaseURL: strings.TrimSuffix(restConfig.Host, "/") + "/api/v1/namespaces/" + platformNS + "/services/http:frankie-registry:5000/proxy",
				Client:  httpClient,
			},
			Digests: memDigests{},
			Builder: images.KubeBuilder{
				Kube: cs,
				Config: images.BuildConfig{
					Namespace:        "frankie-build",
					RuntimeClassName: "kata", ServiceAccountName: "frankie-build",
					PushHost:       "frankie-registry." + platformNS + ".svc:5000",
					EgressProxyURL: proxyURL, Deadline: 25 * time.Minute,
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("2"),
						corev1.ResourceMemory: resource.MustParse("3Gi"),
					},
					ScratchSize: resource.MustParse("10Gi"),
				},
			},
			PullHost: "localhost:30500",
		}
		// The nonce makes the builds real ones on every run.
		tomlA = fmt.Sprintf("# e2e %d\n[tools]\njq = \"1.7.1\"\n", time.Now().UnixNano())
	})

	It("builds each member's toolchain, then one image holding both", func(ctx SpecContext) {
		combined = images.Combined{Base: runnerImage}
		for repo, toml := range map[string]string{repoA: tomlA, repoB: tomlB} {
			repository, err := images.Repository(repo)
			Expect(err).NotTo(HaveOccurred())
			tc, err := ensurer.Ensure(ctx, repository, images.Inputs{Base: runnerImage, MiseToml: []byte(toml)})
			Expect(err).NotTo(HaveOccurred())
			combined.Members = append(combined.Members, images.CombinedMember{
				Repo: repo, Toolchain: tc, Files: map[string][]byte{"mise.toml": []byte(toml)},
			})
		}
		var err error
		first, err = ensurer.Ensure(ctx, images.CombinedRepository([]string{repoA, repoB}), combined)
		Expect(err).NotTo(HaveOccurred())
		Expect(first.Built).To(BeTrue())
		Expect(first.Ref).To(MatchRegexp(`^localhost:30500/combined/[^@:]+@sha256:[0-9a-f]{64}$`))
	}, SpecTimeout(45*time.Minute))

	It("reuses it for the same set of images", func(ctx SpecContext) {
		again, err := ensurer.Ensure(ctx, images.CombinedRepository([]string{repoA, repoB}), combined)
		Expect(err).NotTo(HaveOccurred())
		Expect(again.Built).To(BeFalse())
		Expect(again.Ref).To(Equal(first.Ref))
	}, SpecTimeout(2*time.Minute))

	It("gives each repository's checkout its own tool version", func(ctx SpecContext) {
		id := domain.NewID().String()
		pod, err := sandbox.AgentPod(sandbox.PodSpec{
			Name: "e2e-combined-" + id[len(id)-12:], Namespace: agentsNS, Image: first.Ref,
			RuntimeClassName: "kata", ServiceAccountName: "frankie-agent",
			RunID: id, StepRunID: id, IssueKey: "e2e-1",
			Limits: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("500m"),
				corev1.ResourceMemory: resource.MustParse("512Mi"),
			},
			WorkspaceSize:  resource.MustParse("1Gi"),
			Deadline:       5 * time.Minute,
			EgressProxyURL: proxyURL,
			// Like an agent pod of a multi-repository issue: each repository
			// checked out under /workspace with its own mise.toml, tools already in the image.
			Env: map[string]string{"MISE_TOML_A": tomlA, "MISE_TOML_B": tomlB},
			Command: []string{"/bin/sh", "-c", `
mkdir -p /workspace/combined-a /workspace/combined-b
printf '%s' "$MISE_TOML_A" > /workspace/combined-a/mise.toml
printf '%s' "$MISE_TOML_B" > /workspace/combined-b/mise.toml
echo "RESULT a $(cd /workspace/combined-a && jq --version 2>&1 | tail -1)"
echo "RESULT b $(cd /workspace/combined-b && jq --version 2>&1 | tail -1)"
`},
		})
		Expect(err).NotTo(HaveOccurred())
		created, err := cs.CoreV1().Pods(agentsNS).Create(ctx, pod, metav1.CreateOptions{})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func(ctx SpecContext) {
			Expect(cs.CoreV1().Pods(agentsNS).Delete(ctx, created.Name, metav1.DeleteOptions{})).To(Succeed())
		})
		results := probeResults(ctx, created.Name)
		Expect(results).To(HaveKeyWithValue("a", "jq-1.7.1"))
		Expect(results).To(HaveKeyWithValue("b", "jq-1.8.0"))
	}, SpecTimeout(8*time.Minute))
})
