# An UNSAFE Terraform ref: a remote backend and a cloud provider with no endpoint
# override. careenage must refuse to run this (exit 4) rather than risk reaching a
# real cloud. Used as the Terraform negative control in milestone5.sh.
terraform {
  required_version = ">= 1.5.0"

  backend "s3" {
    bucket = "acme-prod-tfstate"
    key    = "platform/terraform.tfstate"
    region = "us-east-1"
  }

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.60"
    }
  }
}

provider "aws" {
  region = "us-east-1"
}
