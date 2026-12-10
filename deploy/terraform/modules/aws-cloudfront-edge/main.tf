# CloudFront + Lambda@Edge deployment of the FORA edge worker: the same
# shared edge application the Cloudflare worker runs, on the runtime a
# Route 53-hosted domain gets. The function verifies Ed25519 signed URLs at
# viewer-request and passes authorized requests through, so CloudFront fetches
# the custom origin and content bodies never transit the function.
#
# EVERYTHING in this module must live in us-east-1: Lambda@Edge functions and
# the ACM certificate CloudFront serves are only accepted from there. The
# instantiating stack passes a us-east-1 provider (providers = { aws = ... });
# the precondition on the function turns a wrong-region provider into a
# plan/apply error instead of a confusing AWS rejection.

data "aws_region" "current" {}

# ── TLS certificate (DNS-validated in the Route 53 zone) ─────────────────────

resource "aws_acm_certificate" "this" {
  domain_name       = var.hostname
  validation_method = "DNS"

  lifecycle {
    create_before_destroy = true
  }
}

# Exactly one validation option exists because the certificate names exactly
# one domain; one() keeps this a single plain resource instead of a for_each
# over a computed set (which cannot be planned before the certificate exists).
locals {
  domain_validation = one(aws_acm_certificate.this.domain_validation_options)
}

resource "aws_route53_record" "validation" {
  zone_id = var.zone_id
  name    = local.domain_validation.resource_record_name
  type    = local.domain_validation.resource_record_type
  ttl     = 60
  records = [local.domain_validation.resource_record_value]
  # Same collision posture as the route53-dns module: a leftover validation
  # record from a previous deployment fails the apply and is retired through
  # whatever manages it, never silently taken over.
  allow_overwrite = false
}

resource "aws_acm_certificate_validation" "this" {
  certificate_arn         = aws_acm_certificate.this.arn
  validation_record_fqdns = [aws_route53_record.validation.fqdn]
}

# ── Lambda@Edge function ─────────────────────────────────────────────────────

# Plain jsonencode (not the aws_iam_policy_document data source) so the
# policy content is known at plan time and the module's test suite can assert
# on it — a mocked data source would return fabricated values.
locals {
  # Both principals are required: lambda.amazonaws.com runs the function,
  # edgelambda.amazonaws.com is what CloudFront's replication service assumes
  # when it copies the function to the edge locations.
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Action    = "sts:AssumeRole"
      Principal = { Service = ["lambda.amazonaws.com", "edgelambda.amazonaws.com"] }
    }]
  })

  # Region wildcard on purpose: Lambda@Edge writes logs in the region that
  # SERVED the request, under a log group whose name carries the deployment
  # region as a prefix (/aws/lambda/us-east-1.<function> in every serving
  # region). A single-region grant silently loses every request served
  # elsewhere. The log-group name stays scoped.
  #
  # Log Group actions (CreateLogGroup) require a Log Group ARN format (no trailing :*),
  # while Log Stream actions (CreateLogStream, PutLogEvents) require a Log Stream ARN
  # format (ending in :*). Keeping both statements complies with CloudWatch Logs IAM
  # requirements (April 2027 lifecycle update).
  logs_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect = "Allow"
        Action = [
          "logs:CreateLogGroup",
        ]
        Resource = "arn:aws:logs:*:*:log-group:/aws/lambda/*.${var.name_prefix}-edge"
      },
      {
        Effect = "Allow"
        Action = [
          "logs:CreateLogStream",
          "logs:PutLogEvents",
        ]
        Resource = "arn:aws:logs:*:*:log-group:/aws/lambda/*.${var.name_prefix}-edge:*"
      },
    ]
  })
}

resource "aws_iam_role" "edge" {
  name               = "${var.name_prefix}-edge-role"
  assume_role_policy = local.assume_role_policy

  lifecycle {
    create_before_destroy = true
  }
}

resource "aws_iam_role_policy" "edge_logs" {
  name   = "${var.name_prefix}-edge-logs"
  role   = aws_iam_role.edge.id
  policy = local.logs_policy

  lifecycle {
    create_before_destroy = true
  }
}

resource "aws_lambda_function" "edge" {
  function_name    = "${var.name_prefix}-edge"
  filename         = var.lambda_zip_path
  source_code_hash = filebase64sha256(var.lambda_zip_path)
  handler          = "index.handler"
  runtime          = "nodejs22.x"
  role             = aws_iam_role.edge.arn

  # Viewer-request caps: 128 MB memory, 5 second timeout. The function only
  # verifies and answers small JSON, so the caps are also the right size.
  memory_size = 128
  timeout     = 5

  # CloudFront only associates a PUBLISHED VERSION (the qualified ARN below),
  # never $LATEST.
  publish = true

  # Create the replacement before destroying the old one. AWS refuses to delete
  # a Lambda@Edge function while CloudFront still holds replicas of it (they
  # drain over hours), so in destroy-then-create order a rename fails before
  # the new function exists and the edge stays on the old one. The role and
  # its policy carry the same flag because the function depends on them.
  lifecycle {
    create_before_destroy = true

    precondition {
      condition     = data.aws_region.current.name == "us-east-1"
      error_message = "Lambda@Edge functions (and the ACM certificate CloudFront serves) must be created in us-east-1 — instantiate this module with a us-east-1 provider."
    }
  }
}

# ── CloudFront distribution ──────────────────────────────────────────────────

data "aws_cloudfront_cache_policy" "caching_disabled" {
  name = "Managed-CachingDisabled"
}

# Forwards every viewer header EXCEPT Host (plus all cookies and the full
# query string) to the origin. Host must not be forwarded: the origin serves
# TLS and virtual-hosts for its OWN name, and receiving the distribution's
# hostname instead would route the request wrong.
data "aws_cloudfront_origin_request_policy" "all_viewer_except_host" {
  name = "Managed-AllViewerExceptHostHeader"
}

# The optional S3 origin's access control: CloudFront signs every request to
# the bucket (SigV4), so the bucket stays private and answers nobody else.
resource "aws_cloudfront_origin_access_control" "s3" {
  count = var.s3_origin == null ? 0 : 1

  name                              = "${var.name_prefix}-s3"
  origin_access_control_origin_type = "s3"
  signing_behavior                  = "always"
  signing_protocol                  = "sigv4"
}

# The one function association every behavior carries. The QUALIFIED
# (versioned) ARN, because publish = true above exists for it; and no body:
# the function verifies the URL and headers only, and request bodies flow to
# the origin on pass-through without ever being exposed to it.
locals {
  edge_association = {
    event_type   = "viewer-request"
    lambda_arn   = aws_lambda_function.edge.qualified_arn
    include_body = false
  }
}

resource "aws_cloudfront_distribution" "this" {
  enabled         = true
  is_ipv6_enabled = true
  comment         = "${var.name_prefix} edge worker"
  aliases         = [var.hostname]
  price_class     = var.price_class
  http_version    = "http2and3"

  origin {
    origin_id   = "${var.name_prefix}-origin"
    domain_name = var.origin_domain

    custom_origin_config {
      http_port              = 80
      https_port             = 443
      origin_protocol_policy = "https-only"
      origin_ssl_protocols   = ["TLSv1.2"]
    }
  }

  dynamic "origin" {
    for_each = var.s3_origin == null ? [] : [var.s3_origin]
    content {
      origin_id                = "${var.name_prefix}-s3"
      domain_name              = origin.value.bucket_regional_domain_name
      origin_access_control_id = aws_cloudfront_origin_access_control.s3[0].id
    }
  }

  # ONE behavior by default: the shared app answers its well-known routes,
  # and hands the publisher's own discovery document and RSL file back to
  # CloudFront, before its bot gate, so nothing needs a function-bypass
  # behavior, and a single behavior keeps a single code path. Caching is disabled for the
  # demo — correctness first — and the viewer-request placement keeps any
  # later caching decision safe, because the function runs on cache hits too.
  default_cache_behavior {
    target_origin_id       = "${var.name_prefix}-origin"
    viewer_protocol_policy = "redirect-to-https"
    # All methods: unsigned non-read traffic (form posts, webhooks) passes
    # through to the origin by design, so CloudFront must accept it.
    allowed_methods = ["GET", "HEAD", "OPTIONS", "PUT", "POST", "PATCH", "DELETE"]
    cached_methods  = ["GET", "HEAD"]
    compress        = true

    cache_policy_id          = data.aws_cloudfront_cache_policy.caching_disabled.id
    origin_request_policy_id = data.aws_cloudfront_origin_request_policy.all_viewer_except_host.id

    # Explicitly empty, never omitted: no trusted key groups exist in this
    # design — Ed25519 verification happens inside the function, and
    # CloudFront's native signed-URL check (RSA-only) stays off. An omitted
    # attribute would read as "leave whatever is there", not as "none".
    trusted_key_groups = []

    lambda_function_association {
      event_type   = local.edge_association.event_type
      lambda_arn   = local.edge_association.lambda_arn
      include_body = local.edge_association.include_body
    }
  }

  # The S3 paths: the same function at viewer-request, so a signed URL is
  # required exactly as on the default behavior. No origin request policy:
  # S3 needs no viewer header, query string or cookie, and CloudFront signs
  # the request to the bucket itself. Read methods only, since S3 serves
  # nothing else here.
  dynamic "ordered_cache_behavior" {
    for_each = var.s3_origin == null ? [] : var.s3_origin.path_patterns
    content {
      path_pattern           = ordered_cache_behavior.value
      target_origin_id       = "${var.name_prefix}-s3"
      viewer_protocol_policy = "redirect-to-https"
      allowed_methods        = ["GET", "HEAD"]
      cached_methods         = ["GET", "HEAD"]
      compress               = false
      cache_policy_id        = data.aws_cloudfront_cache_policy.caching_disabled.id
      trusted_key_groups     = []

      lambda_function_association {
        event_type   = local.edge_association.event_type
        lambda_arn   = local.edge_association.lambda_arn
        include_body = local.edge_association.include_body
      }
    }
  }

  restrictions {
    geo_restriction {
      restriction_type = "none"
    }
  }

  viewer_certificate {
    acm_certificate_arn      = aws_acm_certificate_validation.this.certificate_arn
    ssl_support_method       = "sni-only"
    minimum_protocol_version = "TLSv1.2_2021"
  }
}
