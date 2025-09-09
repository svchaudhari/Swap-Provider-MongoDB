package organization

import (
	"context"

	"github.com/pkg/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	xpv1 "github.com/crossplane/crossplane-runtime/apis/common/v1"
	"github.com/crossplane/crossplane-runtime/pkg/connection"
	"github.com/crossplane/crossplane-runtime/pkg/controller"
	"github.com/crossplane/crossplane-runtime/pkg/event"
	"github.com/crossplane/crossplane-runtime/pkg/logging"
	"github.com/crossplane/crossplane-runtime/pkg/meta"
	"github.com/crossplane/crossplane-runtime/pkg/ratelimiter"
	"github.com/crossplane/crossplane-runtime/pkg/reconciler/managed"
	"github.com/crossplane/crossplane-runtime/pkg/resource"

	"github.com/svchaudhari/provider-mongodb-swap/apis/organization/v1alpha1"
	apisv1alpha1 "github.com/svchaudhari/provider-mongodb-swap/apis/v1alpha1"
	svc "github.com/svchaudhari/provider-mongodb-swap/internal/clients/mongodb"
	awsclient "github.com/svchaudhari/provider-mongodb-swap/internal/clients/aws"
	"github.com/svchaudhari/provider-mongodb-swap/internal/controller/features"
)

const (
	errNotOrganization = "managed resource is not an Organization custom resource"
	errTrackPCUsage    = "cannot track ProviderConfig usage"
	errGetPC           = "cannot get ProviderConfig"
	errInvalidPCConfig = "ProviderConfig must use AWS Secret containing publicKey and privateKey"
	errAWSClient       = "cannot create AWS client"
	errNoOrgSecret     = "org API key secret not set in status"
)

const CredentialsSourceAWS = "AWS"

// Setup adds a controller that reconciles Organization managed resources.
func Setup(mgr ctrl.Manager, o controller.Options) error {
	name := managed.ControllerName(v1alpha1.OrganizationGroupKind)

	cps := []managed.ConnectionPublisher{managed.NewAPISecretPublisher(mgr.GetClient(), mgr.GetScheme())}
	if o.Features.Enabled(features.EnableAlphaExternalSecretStores) {
		cps = append(cps, connection.NewDetailsManager(mgr.GetClient(), apisv1alpha1.StoreConfigGroupVersionKind))
	}

	r := managed.NewReconciler(
		mgr,
		resource.ManagedKind(v1alpha1.OrganizationGroupVersionKind),
		managed.WithExternalConnecter(&connector{
			kube:           mgr.GetClient(),
			usage:          resource.NewProviderConfigUsageTracker(mgr.GetClient(), &apisv1alpha1.ProviderConfigUsage{}),
			logger:         o.Logger,
			newServiceFn:   svc.NewService,
			newAWSClientFn: awsclient.NewClient,
		}),
		managed.WithInitializers(),
		managed.WithLogger(o.Logger.WithValues("controller", name)),
		managed.WithRecorder(event.NewAPIRecorder(mgr.GetEventRecorderFor(name))),
		managed.WithConnectionPublishers(cps...),
	)

	return ctrl.NewControllerManagedBy(mgr).
		Named(name).
		WithOptions(o.ForControllerRuntime()).
		For(&v1alpha1.Organization{}).
		Complete(ratelimiter.NewReconciler(name, r, o.GlobalRateLimiter))
}

type connector struct {
	kube           client.Client
	usage          resource.Tracker
	logger         logging.Logger
	newServiceFn   func(creds svc.Credentials) svc.Service
	newAWSClientFn func(ctx context.Context, region string) (*awsclient.Client, error)
}

func (c *connector) Connect(ctx context.Context, mg resource.Managed) (managed.ExternalClient, error) {
	cr, ok := mg.(*v1alpha1.Organization)
	if !ok {
		return nil, errors.New(errNotOrganization)
	}

	if err := c.usage.Track(ctx, mg); err != nil {
		return nil, errors.Wrap(err, errTrackPCUsage)
	}

	pc := &apisv1alpha1.ProviderConfig{}
	ref := cr.GetProviderConfigReference()
	if ref == nil || ref.Name == "" {
		return nil, errors.New(errGetPC)
	}
	if err := c.kube.Get(ctx, types.NamespacedName{Name: ref.Name}, pc); err != nil {
		return nil, errors.Wrap(err, errGetPC)
	}

	if pc.Spec.Credentials.Source != CredentialsSourceAWS || pc.Spec.Credentials.AWS == nil || pc.Spec.Credentials.AWS.SecretsManager == nil {
		return nil, errors.New(errInvalidPCConfig)
	}

	awsCfg := pc.Spec.Credentials.AWS.SecretsManager
	if awsCfg.Region == "" {
		return nil, errors.New("AWS region must be specified in ProviderConfig AWS Secrets Manager")
	}
	if awsCfg.SecretName == nil || *awsCfg.SecretName == "" {
		return nil, errors.New("AWS secretName must be specified in ProviderConfig AWS Secrets Manager")
	}

	awsClient, err := c.newAWSClientFn(ctx, awsCfg.Region)
	if err != nil {
		return nil, errors.Wrap(err, errAWSClient)
	}

	credsAWS, err := awsClient.GetSecret(ctx, *awsCfg.SecretName)
	if err != nil {
		c.logger.Debug("cannot get AWS secret from ProviderConfig", "error", err)
		return nil, errors.Wrap(err, "cannot get AWS secret from ProviderConfig")
	}
	if credsAWS.PublicKey == "" || credsAWS.PrivateKey == "" {
		return nil, errors.New("AWS secret must contain both 'publicKey' and 'privateKey'")
	}

	creds := svc.Credentials{
		PublicKey:  credsAWS.PublicKey,
		PrivateKey: credsAWS.PrivateKey,
	}

	return &external{
		kube:         c.kube,
		client:       c.newServiceFn(creds),
		logger:       c.logger,
		awsClient:    awsClient,
		newServiceFn: c.newServiceFn,
	}, nil
}

type external struct {
	kube         client.Client
	client       svc.Service
	logger       logging.Logger
	awsClient    *awsclient.Client
	newServiceFn func(creds svc.Credentials) svc.Service
}

// Helper: get org-specific credentials from Secrets Manager
func (c *external) getOrgCredentials(ctx context.Context, cr *v1alpha1.Organization) (*svc.Credentials, error) {
	secretName := cr.Status.AtProvider.SecretARN
	if secretName == "" && cr.Spec.ForProvider.AWSSecretsConfig.SecretName != nil {
		secretName = *cr.Spec.ForProvider.AWSSecretsConfig.SecretName
	}
	if secretName == "" {
		return nil, errors.New(errNoOrgSecret)
	}

	credsAWS, err := c.awsClient.GetSecret(ctx, secretName)
	if err != nil {
		c.logger.Debug("cannot get org API key from AWS Secrets Manager", "error", err)
		return nil, errors.Wrap(err, "cannot get org API key from AWS Secrets Manager")
	}
	if credsAWS.PublicKey == "" || credsAWS.PrivateKey == "" {
		return nil, errors.New("AWS secret must contain both 'publicKey' and 'privateKey'")
	}

	return &svc.Credentials{
		PublicKey:  credsAWS.PublicKey,
		PrivateKey: credsAWS.PrivateKey,
	}, nil
}

func (c *external) Observe(ctx context.Context, mg resource.Managed) (managed.ExternalObservation, error) {
	cr, ok := mg.(*v1alpha1.Organization)
	if !ok {
		return managed.ExternalObservation{}, errors.New(errNotOrganization)
	}

	orgID := meta.GetExternalName(cr)
	if orgID == "" {
		return managed.ExternalObservation{ResourceExists: false}, nil
	}
	cr.Status.AtProvider.OrgID = orgID

	// Use org-specific credentials
	creds, err := c.getOrgCredentials(ctx, cr)
	if err != nil {
		return managed.ExternalObservation{}, err
	}
	orgClient := c.client
	if creds != nil {
		orgClient = c.newServiceFn(*creds)
	}

	resp, err := orgClient.GetOrganization(ctx, orgID)
	if err != nil {
		if svc.IsNotFoundError(err) {
			return managed.ExternalObservation{ResourceExists: false}, nil
		}
		c.logger.Debug("cannot get organization", "error", err)
		return managed.ExternalObservation{}, err
	}
	if resp.IsDeleted {
		return managed.ExternalObservation{ResourceExists: false}, nil
	}
	cr.Status.AtProvider.OrgName = resp.Name

	// ? Ensure SecretARN is reflected in status if already created
	if cr.Status.AtProvider.SecretARN == "" && cr.Spec.ForProvider.AWSSecretsConfig.SecretName != nil {
		cr.Status.AtProvider.SecretARN = *cr.Spec.ForProvider.AWSSecretsConfig.SecretName
	}

	cr.SetConditions(xpv1.Available())
	return managed.ExternalObservation{
		ResourceExists:   true,
		ResourceUpToDate: true,
	}, nil
}

func (c *external) Create(ctx context.Context, mg resource.Managed) (managed.ExternalCreation, error) {
	cr, ok := mg.(*v1alpha1.Organization)
	if !ok {
		return managed.ExternalCreation{}, errors.New(errNotOrganization)
	}
	if cr.Name == "" {
		return managed.ExternalCreation{}, errors.New("organization name cannot be empty")
	}

	c.logger.Debug("Creating Atlas organization", "name", cr.Name)
	org, apiKey, err := c.client.CreateOrganization(ctx, svc.CreateOrganizationInput{
		Name:    cr.Name,
		OwnerID: cr.Spec.ForProvider.OwnerID,
		APIKey: svc.APIKey{
			Description: cr.Spec.ForProvider.APIKey.Description,
			Roles:       cr.Spec.ForProvider.APIKey.Roles,
		},
	})
	if err != nil {
		c.logger.Debug("failed to create organization or API key", "error", err)
		return managed.ExternalCreation{}, err
	}

	meta.SetExternalName(cr, org.ID)
	cr.Status.AtProvider.OrgID = org.ID
	cr.Status.AtProvider.OrgName = org.Name

	if cr.Spec.ForProvider.AWSSecretsConfig.SecretName != nil && *cr.Spec.ForProvider.AWSSecretsConfig.SecretName != "" {
		c.logger.Debug("Storing API key in AWS Secrets Manager", "orgID", org.ID)
		creds := awsclient.MongoDBAPICredentials{
			PublicKey:  apiKey.PublicKey,
			PrivateKey: apiKey.PrivateKey,
			OrgID:      org.ID,
			Roles:      cr.Spec.ForProvider.APIKey.Roles,
		}

		var kmsKey *string
		if cr.Spec.ForProvider.AWSSecretsConfig.KMSKeyID != nil {
			kmsKey = cr.Spec.ForProvider.AWSSecretsConfig.KMSKeyID
		}

		secretARN, err := c.awsClient.PutSecret(ctx, *cr.Spec.ForProvider.AWSSecretsConfig.SecretName, creds, kmsKey)
		if err != nil {
			c.logger.Debug("failed to store new API key in AWS Secrets Manager", "error", err)
			_ = c.client.DeleteOrganization(ctx, org.ID)
			return managed.ExternalCreation{}, errors.Wrap(err, "failed to store new API key in AWS Secrets Manager")
		}

		// ? Update CR status with ARN and KMS key
		cr.Status.AtProvider.SecretARN = secretARN
		if kmsKey != nil {
			cr.Status.AtProvider.KMSKeyID = *kmsKey
		}
	}

	c.logger.Info("Successfully created organization and API key", "orgID", org.ID)
	return managed.ExternalCreation{
		ConnectionDetails: managed.ConnectionDetails{
			"publicKey":  []byte(apiKey.PublicKey),
			"privateKey": []byte(apiKey.PrivateKey),
			"secretARN":  []byte(cr.Status.AtProvider.SecretARN),
		},
	}, nil
}

func (c *external) Update(ctx context.Context, mg resource.Managed) (managed.ExternalUpdate, error) {
	return managed.ExternalUpdate{}, errors.New("update not supported")
}

func (c *external) Delete(ctx context.Context, mg resource.Managed) error {
	cr, ok := mg.(*v1alpha1.Organization)
	if !ok {
		return errors.New(errNotOrganization)
	}

	// Use org-specific credentials for deletion
	creds, err := c.getOrgCredentials(ctx, cr)
	if err != nil {
		return err
	}
	orgClient := c.client
	if creds != nil {
		orgClient = c.newServiceFn(*creds)
	}

	c.logger.Debug("Deleting Atlas organization", "orgID", meta.GetExternalName(cr))
	return orgClient.DeleteOrganization(ctx, meta.GetExternalName(cr))
}
