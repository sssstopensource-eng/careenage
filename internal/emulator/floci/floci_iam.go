package floci

import (
	"context"
	"errors"
	"fmt"

	aws "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/iam/types"

	"github.com/forrestthomas/careenage/internal/emulator"
)

// EnsureUser idempotently creates an IAM user with the named policy attached,
// and returns its access key. Every call talks to the emulator over its own
// endpoint using the seeded deployer principal, so no AWS credential is needed.
//
// It is idempotent: an existing user, policy or attachment is treated as
// success, so re-running a bed bring-up does not fail.
func (e *Emulator) EnsureUser(ctx context.Context, user emulator.IAMUser, policy emulator.IAMPolicy) (emulator.Credentials, error) {
	client := e.iamClient()

	policyArn := fmt.Sprintf("arn:aws:iam::%s:policy/%s", e.accountID, policy.Name)
	if err := e.ensurePolicy(ctx, client, policy); err != nil {
		return emulator.Credentials{}, err
	}
	if err := e.ensureUser(ctx, client, user.Name); err != nil {
		return emulator.Credentials{}, err
	}
	if _, err := client.AttachUserPolicy(ctx, &iam.AttachUserPolicyInput{
		UserName:  aws.String(user.Name),
		PolicyArn: aws.String(policyArn),
	}); err != nil {
		return emulator.Credentials{}, fmt.Errorf("attach policy %s to %s: %w", policy.Name, user.Name, err)
	}

	// Reuse an existing key if the user already has one, so re-running is safe.
	existing, err := client.ListAccessKeys(ctx, &iam.ListAccessKeysInput{UserName: aws.String(user.Name)})
	if err == nil && len(existing.AccessKeyMetadata) > 0 {
		// We cannot read an existing secret back, so rotate: delete and make new.
		for _, k := range existing.AccessKeyMetadata {
			_, _ = client.DeleteAccessKey(ctx, &iam.DeleteAccessKeyInput{
				UserName:    aws.String(user.Name),
				AccessKeyId: k.AccessKeyId,
			})
		}
	}
	key, err := client.CreateAccessKey(ctx, &iam.CreateAccessKeyInput{UserName: aws.String(user.Name)})
	if err != nil {
		return emulator.Credentials{}, fmt.Errorf("create access key for %s: %w", user.Name, err)
	}
	return emulator.Credentials{
		AccessKeyID:     aws.ToString(key.AccessKey.AccessKeyId),
		SecretAccessKey: aws.ToString(key.AccessKey.SecretAccessKey),
	}, nil
}

func (e *Emulator) ensurePolicy(ctx context.Context, client *iam.Client, policy emulator.IAMPolicy) error {
	_, err := client.CreatePolicy(ctx, &iam.CreatePolicyInput{
		PolicyName:     aws.String(policy.Name),
		PolicyDocument: aws.String(policy.Document),
	})
	if err == nil {
		return nil
	}
	var exists *types.EntityAlreadyExistsException
	if errors.As(err, &exists) {
		return nil
	}
	return fmt.Errorf("create policy %s: %w", policy.Name, err)
}

func (e *Emulator) ensureUser(ctx context.Context, client *iam.Client, name string) error {
	_, err := client.CreateUser(ctx, &iam.CreateUserInput{UserName: aws.String(name)})
	if err == nil {
		return nil
	}
	var exists *types.EntityAlreadyExistsException
	if errors.As(err, &exists) {
		return nil
	}
	return fmt.Errorf("create user %s: %w", name, err)
}

// iamClient builds an IAM client pointed at the emulator, authenticated as the
// seeded deployer principal.
func (e *Emulator) iamClient() *iam.Client {
	admin := e.Credentials() // the seeded deployer: floci / floci
	cfg := aws.Config{
		Region:      e.region,
		Credentials: credentials.NewStaticCredentialsProvider(admin.AccessKeyID, admin.SecretAccessKey, ""),
	}
	return iam.NewFromConfig(cfg, func(o *iam.Options) {
		o.BaseEndpoint = aws.String(e.HostEndpoint())
	})
}
