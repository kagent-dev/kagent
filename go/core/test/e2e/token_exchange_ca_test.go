package e2e_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"

	kagentenv "github.com/kagent-dev/kagent/go/core/pkg/env"
	"github.com/kagent-dev/kagent/go/core/test/e2efixture"
)

const (
	// tokenExchangeTrustBundle is the ClusterTrustBundle the Substrate chart
	// mounts into the egress gateway by default.
	tokenExchangeTrustBundle = "atenet-token-exchange-ca"
	// tokenExchangeCASecret keeps the CA between suite runs, so only the first
	// run against a cluster restarts the gateway.
	tokenExchangeCASecret = "e2e-token-exchange-ca"
	// tokenExchangeCAAnnotation records on the gateway's pods which CA they
	// started with.
	tokenExchangeCAAnnotation = "e2e.kagent.dev/token-exchange-ca"
)

// tokenExchangeCA is a private CA the egress gateway trusts for token
// endpoints. Tests sign a certificate for their own endpoint with it.
type tokenExchangeCA struct {
	certificate *x509.Certificate
	key         *ecdsa.PrivateKey
}

// The suite's CA, or the reason it could not be prepared. Only the tests that
// need the CA fail on the error.
var (
	suiteTokenExchangeCA    *tokenExchangeCA
	errSuiteTokenExchangeCA = errors.New("the suite did not prepare a token exchange CA; " + kagentenv.E2EAPIURL.Name() + " is unset")
)

// prepareTokenExchangeCA makes the egress gateway trust one CA for the whole
// suite. The gateway reads its token endpoint roots only at startup, so this
// runs before any test: a restart here interrupts nothing, and tests that
// exchange tokens can run concurrently. A cluster that already trusts the
// stored CA is left alone.
func prepareTokenExchangeCA(ctx context.Context) (*tokenExchangeCA, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	cfg, err := config.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("load Kubernetes config: %w", err)
	}
	kube, err := ctrlclient.New(cfg, ctrlclient.Options{Scheme: e2efixture.Scheme})
	if err != nil {
		return nil, fmt.Errorf("create Kubernetes client: %w", err)
	}
	ca, caPEM, err := storedTokenExchangeCA(ctx, kube)
	if err != nil {
		return nil, err
	}
	if err := publishTokenExchangeCA(ctx, kube, caPEM); err != nil {
		return nil, err
	}
	fingerprint := sha256.Sum256(ca.certificate.Raw)
	if err := restartEgressGatewayFor(ctx, kube, hex.EncodeToString(fingerprint[:])); err != nil {
		return nil, err
	}
	return ca, nil
}

// storedTokenExchangeCA returns the CA kept in the cluster, creating it on the
// first run.
func storedTokenExchangeCA(ctx context.Context, kube ctrlclient.Client) (*tokenExchangeCA, []byte, error) {
	namespace := kagentenv.E2ESandboxNamespace.Get()
	if namespace == "" {
		namespace = kagentenv.E2ESandboxNamespace.DefaultValue()
	}
	secret := &corev1.Secret{}
	key := ctrlclient.ObjectKey{Namespace: namespace, Name: tokenExchangeCASecret}
	err := kube.Get(ctx, key, secret)
	if apierrors.IsNotFound(err) {
		generated, generateErr := newTokenExchangeCASecret(key)
		if generateErr != nil {
			return nil, nil, generateErr
		}
		// Another run against this cluster may create it first; use theirs.
		if err = kube.Create(ctx, generated); apierrors.IsAlreadyExists(err) {
			err = kube.Get(ctx, key, secret)
		} else {
			secret = generated
		}
	}
	if err != nil {
		return nil, nil, fmt.Errorf("store token exchange CA: %w", err)
	}
	pair, err := tls.X509KeyPair(secret.Data[corev1.TLSCertKey], secret.Data[corev1.TLSPrivateKeyKey])
	if err != nil {
		return nil, nil, fmt.Errorf("parse token exchange CA in Secret %s: %w", key, err)
	}
	caKey, ok := pair.PrivateKey.(*ecdsa.PrivateKey)
	if !ok {
		return nil, nil, fmt.Errorf("token exchange CA in Secret %s has a %T key, want ECDSA", key, pair.PrivateKey)
	}
	certificate, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, nil, fmt.Errorf("parse token exchange CA certificate: %w", err)
	}
	return &tokenExchangeCA{certificate: certificate, key: caKey}, secret.Data[corev1.TLSCertKey], nil
}

func newTokenExchangeCASecret(key ctrlclient.ObjectKey) (*corev1.Secret, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate token exchange CA key: %w", err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: "kagent e2e token exchange CA"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.AddDate(1, 0, 0),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, fmt.Errorf("create token exchange CA certificate: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(caKey)
	if err != nil {
		return nil, fmt.Errorf("encode token exchange CA key: %w", err)
	}
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name},
		Type:       corev1.SecretTypeTLS,
		Data: map[string][]byte{
			corev1.TLSCertKey:       pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			corev1.TLSPrivateKeyKey: pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
		},
	}, nil
}

// publishTokenExchangeCA writes caPEM to the trust bundle the gateway mounts.
func publishTokenExchangeCA(ctx context.Context, kube ctrlclient.Client, caPEM []byte) error {
	// The served version depends on the cluster's Kubernetes release.
	mapping, err := kube.RESTMapper().RESTMapping(schema.GroupKind{Group: "certificates.k8s.io", Kind: "ClusterTrustBundle"})
	if err != nil {
		return fmt.Errorf("find the ClusterTrustBundle API: %w", err)
	}
	bundle := &unstructured.Unstructured{}
	bundle.SetGroupVersionKind(mapping.GroupVersionKind)
	bundle.SetName(tokenExchangeTrustBundle)
	err = kube.Get(ctx, ctrlclient.ObjectKeyFromObject(bundle), bundle)
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("read ClusterTrustBundle %s: %w", tokenExchangeTrustBundle, err)
	}
	missing := err != nil
	if current, _, _ := unstructured.NestedString(bundle.Object, "spec", "trustBundle"); !missing && current == string(caPEM) {
		return nil
	}
	if err := unstructured.SetNestedField(bundle.Object, string(caPEM), "spec", "trustBundle"); err != nil {
		return err
	}
	if missing {
		err = kube.Create(ctx, bundle)
	} else {
		err = kube.Update(ctx, bundle)
	}
	if err != nil {
		return fmt.Errorf("publish ClusterTrustBundle %s: %w", tokenExchangeTrustBundle, err)
	}
	return nil
}

// restartEgressGatewayFor restarts the gateway unless its pods already started
// with the CA that has this fingerprint, then waits for the rollout.
func restartEgressGatewayFor(ctx context.Context, kube ctrlclient.Client, fingerprint string) error {
	key := ctrlclient.ObjectKey{Namespace: "ate-system", Name: "atenet-egress"}
	gateway := &appsv1.Deployment{}
	if err := kube.Get(ctx, key, gateway); err != nil {
		return fmt.Errorf("read egress gateway %s: %w", key, err)
	}
	if gateway.Spec.Template.Annotations[tokenExchangeCAAnnotation] != fingerprint {
		base := gateway.DeepCopy()
		if gateway.Spec.Template.Annotations == nil {
			gateway.Spec.Template.Annotations = map[string]string{}
		}
		gateway.Spec.Template.Annotations[tokenExchangeCAAnnotation] = fingerprint
		if err := kube.Patch(ctx, gateway, ctrlclient.MergeFrom(base)); err != nil {
			return fmt.Errorf("restart egress gateway %s: %w", key, err)
		}
	}
	err := wait.PollUntilContextCancel(ctx, time.Second, true, func(ctx context.Context) (bool, error) {
		current := &appsv1.Deployment{}
		if err := kube.Get(ctx, key, current); err != nil {
			return false, err
		}
		replicas := ptr.Deref(current.Spec.Replicas, 1)
		status := current.Status
		if status.ObservedGeneration < current.Generation || status.UpdatedReplicas != replicas || status.Replicas != replicas || status.AvailableReplicas != replicas {
			return false, nil
		}
		// The Deployment is complete while replaced pods are still shutting
		// down. Wait for them to go, so no request reaches a draining gateway.
		selector, err := metav1.LabelSelectorAsSelector(current.Spec.Selector)
		if err != nil {
			return false, err
		}
		pods := &corev1.PodList{}
		if err := kube.List(ctx, pods, ctrlclient.InNamespace(key.Namespace), ctrlclient.MatchingLabelsSelector{Selector: selector}); err != nil {
			return false, err
		}
		for _, pod := range pods.Items {
			if pod.DeletionTimestamp != nil {
				return false, nil
			}
		}
		return len(pods.Items) == int(replicas), nil
	})
	if err != nil {
		return fmt.Errorf("wait for egress gateway %s to restart with the token exchange CA: %w", key, err)
	}
	return nil
}

// serverCertificate issues a serving certificate for host, which is a DNS name
// or an IP address.
func (ca *tokenExchangeCA) serverCertificate(host string) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: host},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.certificate, &key.PublicKey, ca.key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}
