<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Feedback\SnsVerifier;
use Mailkern\Tests\Fakes\FakeSns;
use PHPUnit\Framework\TestCase;

/**
 * The SNS signature check, against messages signed with a key made at test time. HeySender's
 * DeliverySnsVerifierTest (commit 8e7b90f): testAnyChangedFieldBreaksTheSignature and
 * testCertificateHostMustBeAmazonSnsOverHttps, plus the regions the ingest service compares.
 */
final class SnsVerifierTest extends TestCase
{
    private const string TOPIC = 'arn:aws:sns:eu-west-1:444455556666:mailkern-feedback-test';

    public function testAGenuineMessageVerifiesInBothSignatureVersions(): void
    {
        $sns = new FakeSns();
        $verifier = new SnsVerifier($sns);
        self::assertTrue($verifier->verify($sns->notification(self::TOPIC, ['eventType' => 'Send'])));
        self::assertTrue($verifier->verify($sns->notification(self::TOPIC, ['eventType' => 'Send'], null, '2')));
        self::assertTrue($verifier->verify($sns->subscriptionConfirmation(self::TOPIC)));
        self::assertTrue($verifier->verify($sns->sign(['Subject' => 'Amazon SES Email Event Notification'] + $sns->notification(self::TOPIC, ['eventType' => 'Send']))));
    }

    public function testAnyChangedFieldBreaksTheSignature(): void
    {
        $sns = new FakeSns();
        $verifier = new SnsVerifier($sns);
        $notification = $sns->notification(self::TOPIC, ['eventType' => 'Bounce']);
        foreach (['Message', 'MessageId', 'Timestamp', 'TopicArn', 'Type'] as $field) {
            $changed = $notification;
            $changed[$field] = $field === 'Type' ? 'SubscriptionConfirmation' : $changed[$field] . 'x';
            self::assertFalse($verifier->verify($changed), $field);
        }
        $confirmation = $sns->subscriptionConfirmation(self::TOPIC);
        foreach (['SubscribeURL', 'Token'] as $field) {
            $changed = $confirmation;
            $changed[$field] .= 'x';
            self::assertFalse($verifier->verify($changed), $field);
        }
        $added = $notification;
        $added['Subject'] = 'Added after signing';
        self::assertFalse($verifier->verify($added), 'a Subject is signed when present');
        $removed = $notification;
        unset($removed['MessageId']);
        self::assertFalse($verifier->verify($removed));
        foreach (['', '!!!', base64_encode('not a signature')] as $signature) {
            self::assertFalse($verifier->verify(['Signature' => $signature] + $notification));
        }
        self::assertFalse($verifier->verify(['SignatureVersion' => '3'] + $notification));
        self::assertFalse($verifier->verify(['Type' => 'Something'] + $notification));
        self::assertFalse($verifier->verify(['Message' => ['an' => 'array']] + $notification));
    }

    public function testCertificateHostMustBeAmazonSnsOverHttps(): void
    {
        $sns = new FakeSns();
        $verifier = new SnsVerifier($sns);
        $notification = $sns->notification(self::TOPIC, ['eventType' => 'Send']);
        foreach ([
            'http://sns.eu-west-1.amazonaws.com/SimpleNotificationService-mailkern-test.pem',
            'https://sns.eu-west-1.amazonaws.com.evil.example/SimpleNotificationService-mailkern-test.pem',
            'https://evil.example/sns.eu-west-1.amazonaws.com/SimpleNotificationService-mailkern-test.pem',
            'https://user@sns.eu-west-1.amazonaws.com/SimpleNotificationService-mailkern-test.pem',
            'https://sns.eu-west-1.amazonaws.com:8443/SimpleNotificationService-mailkern-test.pem',
            'https://sns.eu-west-1.amazonaws.com/SimpleNotificationService-mailkern-test.txt',
            'https://s3.amazonaws.com/SimpleNotificationService-mailkern-test.pem',
        ] as $url) {
            self::assertFalse($verifier->verify(['SigningCertURL' => $url] + $notification), $url);
        }
        self::assertSame([], array_values(array_filter($sns->certificateRequests, static fn (string $u): bool => !str_starts_with($u, 'https://sns.'))), 'no certificate was fetched from anywhere else');
        self::assertTrue(SnsVerifier::isAwsUrl('https://sns.cn-north-1.amazonaws.com.cn/x.pem'));
        self::assertFalse(SnsVerifier::isAwsUrl('https://SNS.eu-west-1.amazonaws.com@evil.example/x.pem'));
    }

    public function testACertificateThatCannotBeFetchedOrIsNotAKeyFailsClosed(): void
    {
        $failing = new class () implements \Mailkern\Feedback\SnsHttp {
            public function certificate(string $url): string
            {
                throw new \RuntimeException('unreachable');
            }

            public function confirmSubscription(string $url): void
            {
            }
        };
        $sns = new FakeSns();
        self::assertFalse((new SnsVerifier($failing))->verify($sns->notification(self::TOPIC, ['eventType' => 'Send'])));
        $garbage = new class () implements \Mailkern\Feedback\SnsHttp {
            public function certificate(string $url): string
            {
                return "-----BEGIN CERTIFICATE-----\nnot a certificate\n-----END CERTIFICATE-----\n";
            }

            public function confirmSubscription(string $url): void
            {
            }
        };
        self::assertFalse((new SnsVerifier($garbage))->verify($sns->notification(self::TOPIC, ['eventType' => 'Send'])));
    }

    public function testRegionsOfTopicsAndCertificateUrls(): void
    {
        self::assertSame('eu-west-1', SnsVerifier::regionOfTopic(self::TOPIC));
        self::assertNull(SnsVerifier::regionOfTopic('arn:aws:sqs:eu-west-1:444455556666:queue'));
        self::assertNull(SnsVerifier::regionOfTopic('arn:aws:sns:eu-west-1:4444:short-account'));
        self::assertSame('us-east-2', SnsVerifier::regionOfUrl('https://sns.us-east-2.amazonaws.com/x.pem'));
        self::assertNull(SnsVerifier::regionOfUrl('http://sns.us-east-2.amazonaws.com/x.pem'));
    }
}
