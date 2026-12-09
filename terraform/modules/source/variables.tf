variable "display_name" {
  description = "Display name of the app registration created in the source tenant."
  type        = string
  default     = "acr-promoter-source-reader"
}

variable "owners" {
  description = "Object IDs of users or service principals that own the app registration. Defaults to the identity running Terraform."
  type        = list(string)
  default     = []
}

variable "source_registry_id" {
  description = "Resource ID of the source container registry."
  type        = string
}

variable "role_definition_name" {
  description = "Role granted on the source registry. AcrPull, or \"Container Registry Repository Reader\" for a registry that uses ABAC repository permissions. Catalog listing needs \"Container Registry Repository Catalog Lister\" in addition on ABAC registries."
  type        = string
  default     = "AcrPull"
}

variable "additional_role_definition_names" {
  description = "Further roles to grant on the source registry, e.g. [\"Container Registry Repository Catalog Lister\"] for an ABAC registry."
  type        = list(string)
  default     = []
}

variable "oidc_issuer_url" {
  description = "OIDC issuer URL of the Kubernetes cluster in the other tenant that runs the promoter."
  type        = string
}

variable "namespace" {
  description = "Kubernetes namespace of the promoter's service account."
  type        = string
  default     = "acr-promoter"
}

variable "service_account_name" {
  description = "Name of the promoter's Kubernetes service account."
  type        = string
  default     = "acr-promoter"
}

variable "audience" {
  description = "Audience of the projected service account token. Azure Workload Identity uses api://AzureADTokenExchange."
  type        = string
  default     = "api://AzureADTokenExchange"
}
