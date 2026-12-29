# Illustrative Terraform input for the scanner, not a standalone deployment.
# References to network and logging resources represent the surrounding platform.
resource "aws_flow_log" "checkout_vpc" {
  vpc_id               = aws_vpc.checkout.id
  traffic_type         = "ALL"
  log_destination_type = "cloud-watch-logs"
  log_destination      = aws_cloudwatch_log_group.vpc_flow_logs.arn
}

resource "aws_lb" "checkout" {
  name               = "checkout-gateway"
  load_balancer_type = "application"
}

resource "aws_security_group" "checkout_web" {
  name = "checkout-web"

  ingress {
    from_port   = 443
    to_port     = 443
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }
}

resource "aws_security_group" "checkout_api" {
  name = "checkout-api"

  ingress {
    from_port       = 3000
    to_port         = 3000
    protocol        = "tcp"
    security_groups = [aws_security_group.checkout_web.id]
  }
}
