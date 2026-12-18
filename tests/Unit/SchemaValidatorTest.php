<?php

declare(strict_types=1);

namespace Mailkern\Tests\Unit;

use Mailkern\Api\SchemaValidator;
use PHPUnit\Framework\TestCase;

/** Schema errors name every field, with the codes and wording of the Rules classes. */
final class SchemaValidatorTest extends TestCase
{
    private const array SCHEMA = [
        'type' => 'object',
        'additionalProperties' => false,
        'required' => ['name'],
        'properties' => [
            'name' => ['type' => 'string', 'minLength' => 1, 'maxLength' => 5],
            'status' => ['type' => 'string', 'enum' => ['active', 'suspended']],
            'tags' => ['type' => 'array', 'uniqueItems' => true, 'items' => ['type' => 'string', 'enum' => ['a', 'b']]],
            'count' => ['type' => 'integer', 'minimum' => 1, 'description' => 'dropped before validation'],
            'when' => ['type' => ['string', 'null'], 'format' => 'date-time'],
        ],
    ];

    public function testAValidBodyHasNoErrorsAndFormatIsOnlyAnAnnotation(): void
    {
        self::assertSame([], (new SchemaValidator())->errors((object) ['name' => 'Acme', 'tags' => ['a'], 'count' => 2, 'when' => 'not a date'], self::SCHEMA));
    }

    public function testEveryFieldIsNamedWithTheRulesVocabulary(): void
    {
        $errors = (new SchemaValidator())->errors((object) ['name' => '', 'status' => 'closed', 'tags' => ['a', 'a'], 'count' => 0, 'plan' => 'x', 'extra' => 1], self::SCHEMA);
        $byPointer = array_column($errors, null, 'pointer');
        self::assertSame(['required', 'Name is required.'], [$byPointer['/name']['code'], $byPointer['/name']['message']]);
        self::assertSame(['enum', 'Status must be one of: active, suspended.'], [$byPointer['/status']['code'], $byPointer['/status']['message']]);
        self::assertSame('unique', $byPointer['/tags']['code']);
        self::assertSame('range', $byPointer['/count']['code']);
        self::assertSame(['unknown_field', 'There is no field "plan" here.'], [$byPointer['/plan']['code'], $byPointer['/plan']['message']]);
        self::assertSame('unknown_field', $byPointer['/extra']['code']);
    }

    public function testTypesLengthsAndMissingFields(): void
    {
        $v = new SchemaValidator();
        self::assertSame([['pointer' => '/name', 'code' => 'required', 'message' => 'Name is required.']], $v->errors(new \stdClass(), self::SCHEMA));
        self::assertSame('Name can be at most 5 characters.', $v->errors((object) ['name' => 'toolong'], self::SCHEMA)[0]['message']);
        self::assertSame(['type', 'Name must be text.'], [$v->errors((object) ['name' => 5], self::SCHEMA)[0]['code'], $v->errors((object) ['name' => 5], self::SCHEMA)[0]['message']]);
        $item = $v->errors((object) ['name' => 'x', 'tags' => ['z']], self::SCHEMA)[0];
        self::assertSame(['/tags/0', 'enum'], [$item['pointer'], $item['code']]);
    }

    /** #708: the form's names, a list that needs a value says so, and a bound is written as people read numbers. */
    public function testMessagesUseTheFormsNamesAndReadableBounds(): void
    {
        self::assertSame('URL', SchemaValidator::label(['url']));
        self::assertSame('Quota in bytes', SchemaValidator::label(['quota', 'bytes']));
        self::assertSame('Each value of events', SchemaValidator::label(['event_types', '0']));
        $schema = [
            'type' => 'object',
            'properties' => [
                'event_types' => ['type' => 'array', 'minItems' => 1, 'items' => ['type' => 'string']],
                'bytes' => ['type' => 'integer', 'minimum' => 1, 'maximum' => 1099511627776],
            ],
        ];
        $v = new SchemaValidator();
        self::assertSame('Choose at least one value for events.', $v->errors((object) ['event_types' => []], $schema)[0]['message']);
        $quota = $v->errors((object) ['bytes' => 1.5e16], $schema)[0]['message'];
        self::assertStringContainsString('1,099,511,627,776 (1 TiB)', $quota);
        foreach ([$v->errors((object) ['event_types' => []], $schema), $v->errors((object) ['bytes' => 0], $schema)] as $errors) {
            self::assertDoesNotMatchRegularExpression('/\.\.|\b0 must|Array should/', $errors[0]['message']);
        }
    }
}
