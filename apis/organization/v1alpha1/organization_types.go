package v1alpha1

import (
	"reflect"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	xpv1 "github.com/crossplane/crossplane-runtime/apis/common/v1"
)

// AWSSecretsManagerReference defines AWS Secrets Manager configuration
type AWSSecretsManagerReference struct {
	// AWS Region where the secret is stored
	Region string `json:"region"`

	// AWS Secrets Manager secret name (required).
	// The controller will update the corresponding Secret value with
	// the Atlas API key after organization creation.
	SecretName *string `json:"secretName,omitempty"`

	// AWS KMS Key ID for encryption (optional).
	// If not provided, AWS default KMS key is used.
	KMSKeyID *string `json:"kmsKeyId,omitempty"`
}

// OrganizationParameters are the configurable fields of an Organization.
type OrganizationParameters struct {
	// Initial API Key configuration for the organization
	APIKey OrganizationAPIKey `json:"apiKey"`

	// Atlas OwnerID (user who will own this organization)
	OwnerID string `json:"ownerID"`

	// AWS Secrets Manager configuration where the API key will be stored
	AWSSecretsConfig AWSSecretsManagerReference `json:"awsSecretsConfig"`
}

// OrganizationAPIKey defines the initial API key details.
type OrganizationAPIKey struct {
	// Description of the API key
	Description string `json:"description"`

	// Roles assigned to the API key
	Roles []string `json:"roles"`
}

// OrganizationObservation are the observable fields of an Organization.
type OrganizationObservation struct {
	// MongoDB Atlas Organization ID
	OrgID string `json:"orgID,omitempty"`

	// MongoDB Atlas Organization Name
	OrgName string `json:"orgName,omitempty"`

	// ARN of the AWS Secrets Manager secret where credentials are stored
	SecretARN string `json:"secretARN,omitempty"`

	// AWS KMS Key ID used for secret encryption (if applicable)
	KMSKeyID string `json:"kmsKeyID,omitempty"`

	// Timestamp of creation
	CreatedAt *metav1.Time `json:"createdAt,omitempty"`
}

// OrganizationSpec defines the desired state of an Organization.
type OrganizationSpec struct {
	xpv1.ResourceSpec `json:",inline"`
	ForProvider       OrganizationParameters `json:"forProvider"`
}

// OrganizationStatus represents the observed state of an Organization.
type OrganizationStatus struct {
	xpv1.ResourceStatus `json:",inline"`
	AtProvider          OrganizationObservation `json:"atProvider,omitempty"`
}

// +kubebuilder:object:root=true

// Organization manages MongoDB Atlas organizations with AWS-only credential storage.
// Crossplane will create the org, generate an API key, and store it in AWS Secrets Manager.
// +kubebuilder:printcolumn:name="READY",type="string",JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="SYNCED",type="string",JSONPath=".status.conditions[?(@.type=='Synced')].status"
// +kubebuilder:printcolumn:name="ORG-ID",type="string",JSONPath=".status.atProvider.orgID"
// +kubebuilder:printcolumn:name="SECRET-ARN",type="string",JSONPath=".status.atProvider.secretARN"
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,categories={crossplane,managed,mongodb}
type Organization struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   OrganizationSpec   `json:"spec"`
	Status OrganizationStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// OrganizationList contains a list of Organizations.
type OrganizationList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Organization `json:"items"`
}

// Organization type metadata.
var (
	OrganizationKind             = reflect.TypeOf(Organization{}).Name()
	OrganizationGroupKind        = schema.GroupKind{Group: Group, Kind: OrganizationKind}.String()
	OrganizationKindAPIVersion   = OrganizationKind + "." + SchemeGroupVersion.String()
	OrganizationGroupVersionKind = SchemeGroupVersion.WithKind(OrganizationKind)
)

func init() {
	SchemeBuilder.Register(&Organization{}, &OrganizationList{})
}
