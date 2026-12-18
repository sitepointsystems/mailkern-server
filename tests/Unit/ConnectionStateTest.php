<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\SesConnections\ConnectionState;
use PHPUnit\Framework\TestCase;

/** The state machine of an SES connection: each state, and which fact wins when several apply. */
final class ConnectionStateTest extends TestCase
{
    /**
     * @param array<string, mixed> $facts
     * @return array{state: string, reason: string}
     */
    private static function derive(array $facts): array
    {
        $f = $facts + ['paused' => false, 'hasKey' => true, 'keyVerified' => true, 'keyProblem' => null, 'sendingEnabled' => true, 'feedbackConfigured' => true, 'feedbackProblem' => null, 'sandbox' => false, 'region' => 'eu-west-1'];
        return ConnectionState::derive($f['paused'], $f['hasKey'], $f['keyVerified'], $f['keyProblem'], $f['sendingEnabled'], $f['feedbackConfigured'], $f['feedbackProblem'], $f['sandbox'], $f['region']);
    }

    public function testConnectionStateMachineFromPendingCredentialsToReady(): void
    {
        // The steps a tenant takes, in order: each one moves the connection on by one state.
        self::assertSame('pending_credentials', self::derive(['hasKey' => false, 'keyVerified' => false, 'sendingEnabled' => null, 'feedbackConfigured' => false, 'sandbox' => null])['state']);
        self::assertSame('pending_credentials', self::derive(['keyVerified' => false, 'sendingEnabled' => null, 'feedbackConfigured' => false, 'sandbox' => null])['state'], 'A key that was never checked.');
        self::assertSame('credentials_invalid', self::derive(['keyVerified' => false, 'keyProblem' => 'AWS does not recognise that access key ID.', 'sendingEnabled' => null, 'feedbackConfigured' => false, 'sandbox' => null])['state']);
        self::assertSame('feedback_pending', self::derive(['feedbackConfigured' => false, 'sandbox' => true])['state']);
        self::assertSame('sandbox', self::derive(['sandbox' => true])['state']);
        self::assertSame('ready', self::derive([])['state']);
    }

    public function testEachStateSaysWhatToDoNext(): void
    {
        self::assertStringContainsString('Add an access key', self::derive(['hasKey' => false])['reason']);
        self::assertSame('AWS does not recognise that access key ID.', self::derive(['keyProblem' => 'AWS does not recognise that access key ID.'])['reason'], 'A refused key says why, in AWS\'s terms made plain.');
        self::assertStringContainsString('sandbox in eu-central-1', self::derive(['sandbox' => true, 'region' => 'eu-central-1'])['reason']);
        self::assertStringContainsString('production access', self::derive(['sandbox' => true])['reason']);
        self::assertSame('SNS could not create the feedback topic: AuthorizationError.', self::derive(['feedbackConfigured' => false, 'feedbackProblem' => 'SNS could not create the feedback topic: AuthorizationError.'])['reason']);
        self::assertSame('Ready to send.', self::derive([])['reason']);
        foreach (ConnectionState::ALL as $state) {
            self::assertArrayHasKey($state, ConnectionState::LABELS);
        }
    }

    public function testPausedWinsOverEverythingAndDegradedOverFeedbackAndSandbox(): void
    {
        self::assertSame('paused', self::derive(['paused' => true, 'hasKey' => false])['state']);
        self::assertSame('paused', self::derive(['paused' => true, 'keyProblem' => 'refused'])['state']);
        self::assertSame('degraded', self::derive(['sendingEnabled' => false, 'feedbackConfigured' => false, 'sandbox' => true])['state']);
        self::assertSame('credentials_invalid', self::derive(['keyProblem' => 'refused', 'sendingEnabled' => false])['state'], 'A refused key comes before what the account said earlier.');
        self::assertSame('sandbox', self::derive(['sandbox' => null])['state'], 'Unknown sandbox state counts as sandbox, never as ready.');
    }

    public function testOnlySandboxAndReadyConnectionsMaySend(): void
    {
        self::assertSame(['sandbox', 'ready'], ConnectionState::SENDING);
    }
}
