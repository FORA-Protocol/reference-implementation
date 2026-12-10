# ── The music catalog's audio and feed (S3) ─────────────────────────────────
#
# The catalog's audio clips are too many to bake into the publisher image, so
# they sit in a private bucket the music site's distribution reads through an
# origin access control: /tracks/* on the music hostname goes to the bucket,
# behind the same signed-URL function as every other path. The bucket also
# holds the catalog feed (feed/), which the seed downloads and the Broker reads
# from /feed/* on the music hostname, outside the licensed paths: the bucket
# policy grants the distribution tracks/* and feed/*, and nothing else.
#
# The bucket outlives the VM. redeploy-demo.sh replaces the VM and then seeds
# from the bucket, so the bucket is created and filled once, BEFORE the first
# redeploy, with a targeted apply:
#   terraform apply -target=aws_s3_bucket.music_audio -target=aws_s3_bucket_public_access_block.music_audio
# then scripts/music-catalog-bucket.py upload, then the redeploy, which stops
# before it replaces anything when the bucket holds no verified catalog. The
# bucket policy needs the distribution, so the redeploy's full apply creates
# it. A fresh stack needs no targeted apply: its first apply creates the bucket.

resource "aws_s3_bucket" "music_audio" {
  # A generated suffix: bucket names are global across every AWS account.
  bucket_prefix = "${var.name_prefix}-music-audio-"
}

resource "aws_s3_bucket_public_access_block" "music_audio" {
  bucket = aws_s3_bucket.music_audio.id

  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_policy" "music_audio" {
  count  = var.deploy_edge ? 1 : 0
  bucket = aws_s3_bucket.music_audio.id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid       = "MusicDistributionReadsTracksAndFeed"
      Effect    = "Allow"
      Principal = { Service = "cloudfront.amazonaws.com" }
      Action    = "s3:GetObject"
      Resource  = ["${aws_s3_bucket.music_audio.arn}/tracks/*", "${aws_s3_bucket.music_audio.arn}/feed/*"]
      Condition = { StringEquals = { "AWS:SourceArn" = module.music_edge[0].distribution_arn } }
    }]
  })

  depends_on = [aws_s3_bucket_public_access_block.music_audio]
}
