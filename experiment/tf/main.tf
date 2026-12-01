# Stands in for a long apply: AWS is called at the start, then again after
# the 1-hour STS credentials have expired, all in one Terraform process.
terraform {
  required_providers {
    aws  = { source = "hashicorp/aws" }
    time = { source = "hashicorp/time" }
  }
}

provider "aws" {
  region = "us-east-1"
}

variable "wait" {
  type    = string
  default = "70m"
}

data "aws_caller_identity" "start" {}

resource "time_sleep" "long_apply" {
  create_duration = var.wait
}

# depends_on defers this read to apply time, after the sleep.
data "aws_caller_identity" "after_wait" {
  depends_on = [time_sleep.long_apply]
}

output "start" {
  value = data.aws_caller_identity.start.arn
}

output "after_wait" {
  value = data.aws_caller_identity.after_wait.arn
}
