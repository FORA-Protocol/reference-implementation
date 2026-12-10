# The evidence page's delivery leg. The page reads the edge's record of a
# download from the CloudWatch log groups of the two edge functions, one per
# site. Lambda@Edge names a function's group after its home region, us-east-1,
# and writes it in every region that serves a request.
#
# The page authenticates with an access key of its own IAM user, for the same
# reason the Broker does (see query_discovery.tf): an instance role would need
# the metadata hop limit raised to 2, which would let every container read the
# VM's user data. The user can read those two groups and nothing else.

locals {
  edge_log_groups = [
    "/aws/lambda/us-east-1.${var.name_prefix}-edge",
    "/aws/lambda/us-east-1.${var.name_prefix}-music-edge",
  ]

  ledger_edge_logs = var.deploy_edge ? {
    log_groups            = local.edge_log_groups
    aws_access_key_id     = aws_iam_access_key.ledger_edge_logs[0].id
    aws_secret_access_key = aws_iam_access_key.ledger_edge_logs[0].secret
  } : null
}

resource "aws_iam_user" "ledger_edge_logs" {
  count = var.deploy_edge ? 1 : 0
  name  = "${var.name_prefix}-ledger-edge-logs"
}

resource "aws_iam_user_policy" "ledger_edge_logs" {
  count = var.deploy_edge ? 1 : 0
  name  = "read-edge-delivery-logs"
  user  = aws_iam_user.ledger_edge_logs[0].name

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect = "Allow"
      Action = "logs:FilterLogEvents"
      # Any region, because the groups are written where the request was
      # served; this account only, because an IAM user's policy cannot reach
      # another account's logs.
      Resource = flatten([for g in local.edge_log_groups : [
        "arn:aws:logs:*:*:log-group:${g}",
        "arn:aws:logs:*:*:log-group:${g}:*",
      ]])
    }]
  })
}

resource "aws_iam_access_key" "ledger_edge_logs" {
  count = var.deploy_edge ? 1 : 0
  user  = aws_iam_user.ledger_edge_logs[0].name
}
