# Catalog search for the Broker (query_discovery_enabled). The Broker matches an
# agent's free-text query against the catalog feeds through a Bedrock model:
# the demo feed, which travels in the user data, and, with the music site's
# edge deployed, the music catalog's feed, which is too large for the user data
# and which the Broker fetches from the music hostname at start.
#
# The Broker authenticates with an access key of its own IAM user, written to
# the Broker's key directory on the VM. It does not use an instance role: a
# container reaches a role's credentials only with the metadata hop limit
# raised to 2, and that would also let every container read the VM's user
# data, which carries every secret of the stack. Like the SES user, this
# credential travels in the user data, so it can do exactly one thing.

locals {
  query_discovery_feed = coalesce(var.query_discovery_catalog_file, "${path.module}/../../../fixtures/demo/music.jsonl")

  query_discovery = var.query_discovery_enabled ? {
    catalog_feed          = module.query_index_feed[0].index_feed
    catalog_feed_url      = var.deploy_edge ? "https://${local.music_publisher_fqdn}/feed/feed.jsonl" : null
    model                 = var.query_discovery_model
    result_limit          = var.query_discovery_result_limit
    aws_region            = var.aws_region
    aws_access_key_id     = aws_iam_access_key.broker_model[0].id
    aws_secret_access_key = aws_iam_access_key.broker_model[0].secret
  } : null
}

# Only when the setting is on, so a stack without catalog search never reads
# the feed file.
module "query_index_feed" {
  count  = var.query_discovery_enabled ? 1 : 0
  source = "../../modules/query-index-feed"

  catalog_feed_path = local.query_discovery_feed
  publisher_host    = local.publisher_fqdn
}

resource "aws_iam_user" "broker_model" {
  count = var.query_discovery_enabled ? 1 : 0
  name  = "${var.name_prefix}-broker-model"
}

# query_discovery_model is either a plain model id (amazon.nova-lite-v1:0) or
# the id of an AWS-defined inference profile
# (us.anthropic.claude-haiku-4-5-20251001-v1:0). Bedrock sends a call through a
# profile to one of several regions, and it checks the permission for the
# profile and for the model in the region that serves the call.
#
# A profile id starts with one of the geographic prefixes AWS documents for
# its inference profiles. Only such an id is looked up, so a plain model id
# needs no Bedrock permission at plan time. The lookup fails the plan when
# Bedrock has no profile of that id in aws_region, instead of writing a policy
# that allows nothing.
# ponytail: fixed prefix list; a prefix AWS adds later is read as a plain model
# id, and the Broker's calls are refused until the prefix is added here.
locals {
  query_model_is_profile = can(regex("^(global|us|us-gov|eu|apac|jp|au|ca)\\.", var.query_discovery_model))
}

data "aws_bedrock_inference_profile" "query_model" {
  count                = var.query_discovery_enabled && local.query_model_is_profile ? 1 : 0
  inference_profile_id = var.query_discovery_model
}

locals {
  query_model_profile = one(data.aws_bedrock_inference_profile.query_model)

  query_model_resources = local.query_model_profile != null ? concat(
    [local.query_model_profile.inference_profile_arn],
    local.query_model_profile.models[*].model_arn,
  ) : ["arn:aws:bedrock:${var.aws_region}::foundation-model/${var.query_discovery_model}"]
}

resource "aws_iam_user_policy" "broker_model" {
  count = var.query_discovery_enabled ? 1 : 0
  name  = "invoke-query-model"
  user  = aws_iam_user.broker_model[0].name

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      # The Converse API is authorized as InvokeModel.
      Effect   = "Allow"
      Action   = "bedrock:InvokeModel"
      Resource = local.query_model_resources
    }]
  })
}

resource "aws_iam_access_key" "broker_model" {
  count = var.query_discovery_enabled ? 1 : 0
  user  = aws_iam_user.broker_model[0].name
}
