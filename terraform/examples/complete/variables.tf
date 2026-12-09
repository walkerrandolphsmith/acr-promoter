variable "destination_tenant_id" {
  description = "Tenant that hosts the cluster and the destination registry."
  type        = string
}

variable "destination_subscription_id" {
  description = "Subscription of the cluster and the destination registry."
  type        = string
}

variable "source_tenant_id" {
  description = "Tenant that owns the source registry."
  type        = string
}

variable "source_subscription_id" {
  description = "Subscription of the source registry."
  type        = string
}

variable "aks_name" {
  description = "Name of the AKS cluster that runs the promoter. It needs the OIDC issuer and workload identity enabled."
  type        = string
}

variable "aks_resource_group_name" {
  description = "Resource group of the AKS cluster."
  type        = string
}

variable "identity_resource_group_name" {
  description = "Resource group for the promoter's managed identity."
  type        = string
}

variable "destination_registry_name" {
  description = "Name of the destination registry, e.g. exampleprod."
  type        = string
}

variable "destination_registry_resource_group_name" {
  description = "Resource group of the destination registry."
  type        = string
}

variable "source_registry_name" {
  description = "Name of the source registry, e.g. exampledev."
  type        = string
}

variable "source_registry_resource_group_name" {
  description = "Resource group of the source registry."
  type        = string
}

variable "namespace" {
  description = "Namespace the Helm chart is installed in."
  type        = string
  default     = "acr-promoter"
}

variable "service_account_name" {
  description = "Service account the Helm chart creates (the release's full name by default)."
  type        = string
  default     = "acr-promoter"
}
