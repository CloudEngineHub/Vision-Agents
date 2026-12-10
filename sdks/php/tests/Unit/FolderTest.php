<?php

declare(strict_types=1);

namespace GetStream\VisionAgents\Tests\Unit;

use GetStream\VisionAgents\Exception\ConfigurationException;
use GetStream\VisionAgents\Folder;
use GetStream\VisionAgents\Generated\GreetingMode;
use GetStream\VisionAgents\Json;
use PHPUnit\Framework\Attributes\DataProvider;
use PHPUnit\Framework\TestCase;

final class FolderTest extends TestCase
{
    private string $dir;

    protected function setUp(): void
    {
        $this->dir = sys_get_temp_dir() . '/folder-' . bin2hex(random_bytes(6)) . '/jean';
        $this->write('agent.yaml', "name: jean\nllm: openai/gpt-5.6\n");
        $this->write('instructions.md', "You are Jean.\n");
        $this->write('skills/think.md', "---\ndescription: Work it out\ndeadline: 30s\n---\nReason it through.\n");
        $this->write('knowledge/pricing.md', "# Pricing\n\nA penny.\n");
    }

    protected function tearDown(): void
    {
        exec('rm -rf ' . escapeshellarg(dirname($this->dir)));
    }

    public function testHashMatchesTheGoSdk(): void
    {
        self::assertSame('02a7b2c8428f31e3a2b93ca2f5a6ec70', Folder::load($this->dir)->hash());
    }

    public function testASkillFolderHashesTheWayGoDoes(): void
    {
        $this->write('agent.yaml', "name: jean\nllm: openai/gpt-5.6\nsandbox: daytona\n");
        $this->write('skills/pdf/SKILL.md', "---\ndescription: Fill PDF forms\ndeadline: 2m\n---\nFill the form.\n");
        $this->write('skills/pdf/reference/forms.md', "# Forms\n");
        $this->write('skills/pdf/scripts/fill.py', "print('filled')\n");
        $this->write('skills/pdf/scripts/lib/fill_lib.py', "def fill():\n    return 1\n");
        $this->write('skills/pdf/scripts/__pycache__/fill.cpython-313.pyc', "\xcb\x0d\xff");
        $this->write('skills/pdf/.DS_Store', "\x00\xff");

        $folder = Folder::load($this->dir);

        self::assertSame(['pdf', 'think'], array_map(static fn ($skill) => $skill->name, $folder->skills));
        self::assertSame(120.0, $folder->skills[0]->deadline);
        self::assertSame(
            ['reference/forms.md' => "# Forms\n", 'scripts/fill.py' => "print('filled')\n", 'scripts/lib/fill_lib.py' => "def fill():\n    return 1\n"],
            $folder->skills[0]->files,
        );
        self::assertSame([], $folder->skills[1]->files);
        self::assertSame('e47f7807b97bbcbdee683c6c481d1d36', $folder->hash());
    }

    public function testMovingASkillIntoAFolderKeepsTheHashAndAFileChangesIt(): void
    {
        $before = Folder::load($this->dir)->hash();
        $this->write('skills/think/SKILL.md', (string) file_get_contents($this->dir . '/skills/think.md'));
        unlink($this->dir . '/skills/think.md');

        self::assertSame($before, Folder::load($this->dir)->hash());

        $this->write('skills/think/notes.md', "Check twice.\n");

        self::assertNotSame($before, Folder::load($this->dir)->hash());
    }

    public function testASkillFolderNeedsSkillMd(): void
    {
        $this->write('skills/pdf/reference/forms.md', "# Forms\n");

        $this->expectException(ConfigurationException::class);
        $this->expectExceptionMessage('skills/pdf has no SKILL.md, so it is not a skill');
        Folder::load($this->dir);
    }

    public function testASkillIsEitherAFileOrAFolder(): void
    {
        $this->write('skills/think/SKILL.md', "---\ndescription: Work it out\n---\nReason it through.\n");

        $this->expectException(ConfigurationException::class);
        $this->expectExceptionMessage('skill "think" is both think and think.md');
        Folder::load($this->dir);
    }

    public function testASkillBringsOnlyTextFiles(): void
    {
        $this->write('skills/pdf/SKILL.md', "---\ndescription: Fill PDF forms\n---\nFill the form.\n");
        $this->write('skills/pdf/logo.png', "\x89PNG\xff");

        $this->expectException(ConfigurationException::class);
        $this->expectExceptionMessage('logo.png is not text, and a skill brings only text files');
        Folder::load($this->dir);
    }

    public function testAKnowledgeUrlChangesTheHash(): void
    {
        $this->write('knowledge/urls.yaml', "- https://example.com/plans\n");
        $folder = Folder::load($this->dir);

        self::assertNotSame('02a7b2c8428f31e3a2b93ca2f5a6ec70', $folder->hash());
        self::assertSame('https://example.com/plans', $folder->knowledgeUrls[0]->url);
        self::assertCount(1, $folder->knowledge, 'urls.yaml is a declaration, not a document');
    }

    public function testARefreshScheduleHashesTheWayGoDoes(): void
    {
        $this->write('knowledge/urls.yaml', "- url: https://example.com/plans\n  refresh_hours: 24\n");

        $folder = Folder::load($this->dir);

        self::assertSame(24, $folder->knowledgeUrls[0]->refreshHours);
        self::assertSame('eb700759324810e0cf80e9ecdc7e3d4a', $folder->hash());
    }

    public function testSimulationsHashTheWayGoDoes(): void
    {
        $this->write('knowledge/urls.yaml', "- url: https://example.com/plans\n  refresh_hours: 24\n");
        $this->write('simulations/lunch.yaml', <<<'YAML'
            - name: lunch <&> order
              scenario: "Order a turkey club, then swap it for a veggie wrap/ café."
              assertion: The final order is one veggie wrap.
              variations: 3
              tags:
                team: b
                env: a
            - name: dinner
              scenario: Order soup.
              assertion: One soup.
              mode: audio

            YAML);

        $folder = Folder::load($this->dir);

        self::assertSame(['lunch <&> order', 'dinner'], array_map(static fn ($simulation) => $simulation->name, $folder->simulations ?? []));
        self::assertSame('c3bba1b0ab05b6408805ba25511ffbf7', $folder->hash());
    }

    public function testAnEmptySimulationsDirectoryIsAnEmptyListAndHashesTheWayGoDoes(): void
    {
        mkdir($this->dir . '/simulations');

        $folder = Folder::load($this->dir);

        self::assertSame([], $folder->simulations);
        self::assertSame('06272dda88821ce516e631787b335205', $folder->hash());
    }

    public function testNoSimulationsDirectoryIsNull(): void
    {
        self::assertNull(Folder::load($this->dir)->simulations);
    }

    public function testReadsGreetingSubagentAndHarness(): void
    {
        $this->write('agent.yaml', "greeting:\n  text: Hello there.\n  mode: exact\nsubagent: openai/gpt-5.6\nharness: default\n");

        $settings = Folder::load($this->dir)->settings;

        self::assertSame('Hello there.', $settings->greeting?->text);
        self::assertSame(GreetingMode::Exact, $settings->greeting->mode);
        self::assertSame('openai/gpt-5.6', $settings->subagent);
        self::assertSame('default', $settings->harness);
    }

    /**
     * @return iterable<string, array{string, string}>
     */
    public static function refusedFiles(): iterable
    {
        yield 'refresh_hours of zero' => ['knowledge/urls.yaml', "- url: https://example.com/plans\n  refresh_hours: 0\n"];
        yield 'refresh_hours not a whole number' => ['knowledge/urls.yaml', "- url: https://example.com/plans\n  refresh_hours: 1.5\n"];
        yield 'unknown page key' => ['knowledge/urls.yaml', "- url: https://example.com/plans\n  refresh: 24\n"];
        yield 'unknown simulation key' => ['simulations/a.yaml', "- name: a\n  scenario: s\n  assertion: x\n  turns: 3\n"];
        yield 'simulation without an assertion' => ['simulations/a.yaml', "- name: a\n  scenario: s\n"];
        yield 'simulation in an unknown mode' => ['simulations/a.yaml', "- name: a\n  scenario: s\n  assertion: x\n  mode: video\n"];
        yield 'simulations file not a list' => ['simulations/a.yaml', "name: a\n"];
        yield 'speed, which is gone' => ['agent.yaml', "speed: 1.1\n"];
        yield 'greeting as a string' => ['agent.yaml', "greeting: Hello there.\n"];
        yield 'unknown greeting key' => ['agent.yaml', "greeting:\n  text: Hello there.\n  voice: ash\n"];
    }

    #[DataProvider('refusedFiles')]
    public function testRefusesWhatGoRefusesInTheRestOfTheDirectory(string $file, string $contents): void
    {
        $this->write($file, $contents);

        $this->expectException(ConfigurationException::class);
        Folder::load($this->dir);
    }

    public function testASimulationNameIsUniqueAcrossFiles(): void
    {
        $this->write('simulations/a.yaml', "- name: lunch\n  scenario: s\n  assertion: x\n");
        $this->write('simulations/b.yml', "- name: lunch\n  scenario: s\n  assertion: x\n");

        $this->expectException(ConfigurationException::class);
        $this->expectExceptionMessage('also declared in a.yaml');
        Folder::load($this->dir);
    }

    public function testReadsTheDirectory(): void
    {
        $folder = Folder::load($this->dir);

        self::assertSame('jean', $folder->name);
        self::assertSame('openai/gpt-5.6', $folder->settings->llm);
        self::assertSame('You are Jean.', $folder->instructions);
        self::assertSame('think', $folder->skills[0]->name);
        self::assertSame('Work it out', $folder->skills[0]->description);
        self::assertSame('Reason it through.', $folder->skills[0]->instructions);
        self::assertSame(30.0, $folder->skills[0]->deadline);
        self::assertSame('pricing.md', $folder->knowledge[0]->source);
    }

    /**
     * @return iterable<string, array{string}>
     */
    public static function refused(): iterable
    {
        yield 'misspelt key' => ["name: jean\nlmm: openai/gpt-5.6\n"];
        yield 'too many frames' => ["video:\n  max_frames: 9\n"];
        yield 'keyterms not a list' => ["keyterms: Vision Agents\n"];
        yield 'unknown dispatch key' => ["dispatch:\n  outgoing_call: enabled\n"];
        yield 'unknown sandbox_options key' => ["sandbox_options:\n  memory: 4\n"];
        yield 'sandbox timeout past 30m' => ["sandbox_options:\n  timeout: 2h\n"];
        yield 'sandbox size that is not a number' => ["sandbox_options:\n  cpu: two\n"];
        yield 'sandbox network that is not a boolean' => ["sandbox_options:\n  network: maybe\n"];
    }

    public function testReadsDispatchAsWritten(): void
    {
        $this->write('agent.yaml', "dispatch:\n  incoming_call: enabled\n  text: disabled\n");

        $dispatch = Folder::load($this->dir)->settings->dispatch;

        self::assertSame(['incoming_call' => 'enabled', 'text' => 'disabled'], $dispatch?->toArray());
    }

    #[DataProvider('refused')]
    public function testRefusesWhatGoRefuses(string $declaration): void
    {
        $this->write('agent.yaml', $declaration);

        $this->expectException(ConfigurationException::class);
        Folder::load($this->dir);
    }

    /**
     * @return iterable<string, array{string, string}>
     */
    public static function refusedConnectors(): iterable
    {
        yield 'null entry' => ["connectors:\n  - \n", 'a connector needs a name'];
        yield 'empty name' => ["connectors:\n  - name: ''\n", 'a connector needs a name'];
        yield 'mapping without a name' => ["connectors:\n  - connector: linear\n", 'a connector needs a name'];
        yield 'empty tools' => ["connectors:\n  - name: linear\n    tools: []\n", 'connector "linear": tools: [] grants nothing; leave tools out for every tool'];
        yield 'connection as a map' => ["connectors:\n  - name: linear\n    connection:\n      id: conn_a\n", 'connector "linear": connection must be user, or an app connection\'s id or label'];
        yield 'empty connection' => ["connectors:\n  - name: linear\n    connection: ''\n", 'connector "linear": connection must be user, or an app connection\'s id or label'];
        yield 'unknown key' => ["connectors:\n  - name: linear\n    tool: [search]\n", '"connectors.tool" is not something agent.yaml declares'];
        yield 'not a list' => ["connectors: linear\n", 'connectors must be a list'];
    }

    #[DataProvider('refusedConnectors')]
    public function testRefusesConnectorsTheWayGoDoes(string $declaration, string $message): void
    {
        $this->write('agent.yaml', $declaration);

        $this->expectException(ConfigurationException::class);
        $this->expectExceptionMessage($message);
        Folder::load($this->dir);
    }

    /**
     * end_of_turn is gone: its one knob is floor_control's max_wait_ms.
     */
    public function testRefusesAnEndOfTurn(): void
    {
        $this->write('agent.yaml', "end_of_turn:\n  max_wait_ms: 900\n");

        $this->expectException(ConfigurationException::class);
        $this->expectExceptionMessage('"end_of_turn" is not something agent.yaml declares');
        Folder::load($this->dir);
    }

    /**
     * @return iterable<string, array{string, ?array<string, mixed>}>
     */
    public static function floorControls(): iterable
    {
        yield 'model and wait' => ["floor_control:\n  model: stream/chorus-asr\n  max_wait_ms: 800\n", ['max_wait_ms' => 800, 'model' => 'stream/chorus-asr']];
        yield 'model alone' => ["floor_control: {model: stream/chorus-asr}\n", ['model' => 'stream/chorus-asr']];
        yield 'a null wait' => ["floor_control:\n  model: stream/chorus-asr\n  max_wait_ms: ~\n", ['model' => 'stream/chorus-asr']];
        yield 'a wait for the router to judge' => ["floor_control: {max_wait_ms: 800}\n", ['max_wait_ms' => 800]];
        yield 'empty, no choice again' => ["floor_control: {}\n", []];
        yield 'no value' => ["floor_control:\n", null];
        yield 'null' => ["floor_control: ~\n", null];
        yield 'left out' => ["llm: openai/gpt-5.6\n", null];
    }

    /**
     * floor_control is read as written; which models there are is the router's to say.
     *
     * @param ?array<string, mixed> $chosen
     */
    #[DataProvider('floorControls')]
    public function testReadsFloorControlAsWritten(string $declaration, ?array $chosen): void
    {
        $this->write('agent.yaml', $declaration);

        self::assertSame($chosen, Folder::load($this->dir)->settings->floorControl?->toArray());
    }

    /**
     * @return iterable<string, array{string, string}>
     */
    public static function refusedFloorControls(): iterable
    {
        $mapping = 'floor_control is a mapping of model and, optionally, max_wait_ms';
        yield 'the string it once was' => ["floor_control: stream/chorus-asr\n", $mapping];
        yield 'a list' => ["floor_control: [stream/chorus-asr]\n", $mapping];
        yield 'an empty list' => ["floor_control: []\n", $mapping];
        yield 'a boolean' => ["floor_control: true\n", $mapping];
        yield 'a number' => ["floor_control: 1\n", $mapping];
        yield 'an unknown key' => ["floor_control:\n  model: stream/chorus-asr\n  mode: act\n", '"mode" is not a floor_control setting; model and max_wait_ms are'];
        yield 'a model that is not a string' => ["floor_control:\n  model: 1\n", 'floor_control.model must be a string'];
        yield 'a wait that is not a number' => ["floor_control:\n  model: stream/chorus-asr\n  max_wait_ms: soon\n", 'floor_control.max_wait_ms must be an integer'];
        yield 'a fractional wait' => ["floor_control:\n  model: stream/chorus-asr\n  max_wait_ms: 800.5\n", 'floor_control.max_wait_ms must be an integer'];
    }

    #[DataProvider('refusedFloorControls')]
    public function testRefusesAFloorControlThatCannotBeRead(string $declaration, string $message): void
    {
        $this->write('agent.yaml', $declaration);

        $this->expectException(ConfigurationException::class);
        $this->expectExceptionMessage($message);
        Folder::load($this->dir);
    }

    public function testReadsConnectorsAsWritten(): void
    {
        $this->write('agent.yaml', "connectors:\n  - linear\n  - name: issues\n    connector: linear\n    tools: [search]\n    connection: prod\n    required: false\n");

        $connectors = Folder::load($this->dir)->settings->connectors;

        self::assertSame(['linear', 'issues'], array_map(static fn ($each) => $each->name, $connectors ?? []));
        self::assertSame([null, ['search']], array_map(static fn ($each) => $each->tools, $connectors ?? []));
        self::assertSame(['', 'linear'], array_map(static fn ($each) => $each->connector, $connectors ?? []));
        self::assertSame([null, 'prod'], array_map(static fn ($each) => $each->connection, $connectors ?? []));
        self::assertSame([null, false], array_map(static fn ($each) => $each->required, $connectors ?? []));
    }

    public function testConnectorsLeftOutAreNullAndAnEmptyListIsEmpty(): void
    {
        self::assertNull(Folder::load($this->dir)->settings->connectors);

        $this->write('agent.yaml', "connectors: []\n");

        self::assertSame([], Folder::load($this->dir)->settings->connectors);
    }

    public function testConnectorsAreHashedAsWritten(): void
    {
        $before = Folder::load($this->dir)->hash();
        $this->write('agent.yaml', "name: jean\nllm: openai/gpt-5.6\nconnectors: [linear]\n");

        self::assertNotSame($before, Folder::load($this->dir)->hash());
    }

    /**
     * @return iterable<string, array{string}>
     */
    public static function namedPlugins(): iterable
    {
        yield 'a list' => ["plugins: [sentry]\n"];
        yield 'a list beside connectors' => ["plugins: [linear]\nconnectors: [linear]\n"];
        yield 'a block list' => ["plugins:\n  - sentry\n"];
        yield 'a name' => ["plugins: sentry\n"];
        yield 'a mapping' => ["plugins:\n  sentry: {}\n"];
        yield 'an empty mapping' => ["plugins: {}\n"];
        yield 'a list of an empty name' => ["plugins: ['']\n"];
    }

    #[DataProvider('namedPlugins')]
    public function testRefusesPluginsAndPointsToConnectors(string $declaration): void
    {
        $this->write('agent.yaml', "name: jean\n" . $declaration);

        try {
            Folder::load($this->dir);
            self::fail('a folder that names plugins loaded');
        } catch (ConfigurationException $refused) {
            self::assertSame(
                $this->dir . '/agent.yaml: plugins is no longer read: plugins were replaced by connectors, so name the provider under connectors',
                $refused->getMessage(),
            );
        }
    }

    /**
     * @return iterable<string, array{string}>
     */
    public static function emptyPlugins(): iterable
    {
        yield 'an empty list' => ["plugins: []\n"];
        yield 'no value' => ["plugins:\n"];
        yield 'null' => ["plugins: null\n"];
    }

    #[DataProvider('emptyPlugins')]
    public function testAnEmptyPluginsKeyStillLoads(string $declaration): void
    {
        $this->write('agent.yaml', "name: jean\nllm: openai/gpt-5.6\n" . $declaration);

        $settings = Folder::load($this->dir)->settings;

        self::assertSame('openai/gpt-5.6', $settings->llm);
        self::assertNull($settings->connectors);
    }

    public function testStampRoundTrips(): void
    {
        $folder = Folder::load($this->dir);
        self::assertSame('', $folder->stamp());

        $folder->writeStamp($folder->hash());

        self::assertSame($folder->hash(), $folder->stamp());
        $written = Json::asObject(Json::decode((string) file_get_contents($this->dir . '/.agent_sync')));
        self::assertSame(['hash', 'synced_at'], array_keys($written));
        self::assertMatchesRegularExpression('/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\+00:00$/', Json::string($written, 'synced_at'));
    }

    public function testNeedsAgentYaml(): void
    {
        unlink($this->dir . '/agent.yaml');

        $this->expectException(ConfigurationException::class);
        Folder::load($this->dir);
    }

    /**
     * @return iterable<string, array{array<string, string>, array<string, string>, string, string}>
     */
    public static function linkedOut(): iterable
    {
        $skill = "---\ndescription: Work it out\n---\nReason it through.\n";
        yield 'agent.yaml' => [['agent.yaml' => "name: jean\n"], [], 'agent.yaml', 'agent.yaml'];
        yield 'instructions' => [['notes.md' => "Elsewhere.\n"], [], 'instructions.md', 'notes.md'];
        yield 'guardrail' => [['notes.md' => "Elsewhere.\n"], [], 'guardrail.md', 'notes.md'];
        yield 'skills directory' => [['skills/think.md' => $skill], [], 'skills', 'skills'];
        yield 'skill file' => [['think.md' => $skill], [], 'skills/think.md', 'think.md'];
        yield 'skill folder' => [['other/SKILL.md' => $skill], [], 'skills/other', 'other'];
        yield "skill folder's SKILL.md" => [['SKILL.md' => $skill], [], 'skills/other/SKILL.md', 'SKILL.md'];
        yield 'file in a skill folder' => [['notes.txt' => "Elsewhere.\n"], ['skills/other/SKILL.md' => $skill], 'skills/other/notes.txt', 'notes.txt'];
        yield 'folder in a skill folder' => [['reference/notes.txt' => "Elsewhere.\n"], ['skills/other/SKILL.md' => $skill], 'skills/other/reference', 'reference'];
        yield 'knowledge directory' => [['knowledge/doc.md' => "Elsewhere.\n"], [], 'knowledge', 'knowledge'];
        yield 'knowledge document' => [['doc.md' => "Elsewhere.\n"], [], 'knowledge/doc.md', 'doc.md'];
        yield 'knowledge pages' => [['urls.yaml' => "- https://example.com/elsewhere\n"], [], 'knowledge/urls.yaml', 'urls.yaml'];
        yield 'simulations directory' => [['simulations/calls.yaml' => "[]\n"], [], 'simulations', 'simulations'];
        yield 'simulation file' => [['calls.yaml' => "[]\n"], [], 'simulations/calls.yaml', 'calls.yaml'];
    }

    /**
     * @param array<string, string> $outside
     * @param array<string, string> $inside
     */
    #[DataProvider('linkedOut')]
    public function testAFileLinkedFromOutsideTheAgentDirectoryIsRefused(array $outside, array $inside, string $linked, string $to): void
    {
        $elsewhere = dirname($this->dir) . '/elsewhere';
        foreach ($outside as $name => $contents) {
            $this->write('../elsewhere/' . $name, $contents);
        }
        foreach ($inside as $name => $contents) {
            $this->write($name, $contents);
        }
        $this->link($linked, $elsewhere . '/' . $to);

        $this->expectException(ConfigurationException::class);
        $this->expectExceptionMessage("jean/{$linked} links outside the agent directory");
        Folder::load($this->dir);
    }

    public function testAKnowledgeDirectoryLinkedOneLevelUpIsRefused(): void
    {
        // Nothing else is up there, so only refusing knowledge/ itself stops a walk reading the
        // agent's own files back through it.
        $this->link('knowledge', dirname($this->dir));

        $this->expectException(ConfigurationException::class);
        $this->expectExceptionMessage('jean/knowledge links outside the agent directory');
        Folder::load($this->dir);
    }

    public function testALinkThatStaysInsideTheAgentDirectoryIsRead(): void
    {
        $this->write('shared/notes.md', "Be brief.\n");
        $this->write('shared/pricing.md', "A penny.\n");
        $this->link('instructions.md', 'shared/notes.md');
        $this->write('shared/think.md', "---\ndescription: Work it out\n---\nReason it through.\n");
        $this->link('skills/think.md', '../shared/think.md');
        $this->link('knowledge/pricing.md', '../shared/pricing.md');
        // The agent directory is itself reached through a link, as a checkout often is.
        $through = dirname($this->dir) . '/linked';
        symlink($this->dir, $through);

        $folder = Folder::load($through);

        self::assertSame('Be brief.', $folder->instructions);
        self::assertSame(['Reason it through.'], array_map(static fn ($skill) => $skill->instructions, $folder->skills));
        self::assertSame([['pricing.md', "A penny.\n"]], array_map(static fn ($document) => [$document->source, $document->text], $folder->knowledge));
    }

    public function testAnAgentDirectoryNamedRelativeToTheWorkingDirectoryKeepsItsLinks(): void
    {
        $this->write('shared/pricing.md', "A penny.\n");
        $this->link('knowledge/pricing.md', $this->dir . '/shared/pricing.md');
        // Relative to the working directory, without changing it under the other tests.
        $relative = str_repeat('../', substr_count((string) getcwd(), '/')) . ltrim($this->dir, '/');

        self::assertSame(['pricing.md'], array_map(static fn ($document) => $document->source, Folder::load($relative)->knowledge));

        $this->write('../elsewhere/notes.md', "Elsewhere.\n");
        $this->link('instructions.md', dirname($this->dir) . '/elsewhere/notes.md');
        $this->expectException(ConfigurationException::class);
        $this->expectExceptionMessage('instructions.md links outside the agent directory');
        Folder::load($relative);
    }

    public function testANameThatOnlySharesAPrefixIsComparedAsAWhole(): void
    {
        $this->write('..shared/a.md', "A penny.\n");
        $this->link('knowledge/pricing.md', '../..shared/a.md');

        self::assertSame("A penny.\n", Folder::load($this->dir)->knowledge[0]->text);

        $this->write('../jean-2/notes.md', "Elsewhere.\n");
        $this->link('instructions.md', $this->dir . '-2/notes.md');
        $this->expectException(ConfigurationException::class);
        $this->expectExceptionMessage('instructions.md links outside the agent directory');
        Folder::load($this->dir);
    }

    /**
     * @return iterable<string, array{string}>
     */
    public static function loops(): iterable
    {
        yield 'instructions' => ['instructions.md'];
        yield 'skill file' => ['skills/loop.md'];
        yield 'knowledge document' => ['knowledge/loop.md'];
        yield 'simulation file' => ['simulations/loop.yaml'];
    }

    #[DataProvider('loops')]
    public function testALinkToItselfIsRefused(string $linked): void
    {
        $this->link($linked, $this->dir . '/' . $linked);

        $this->expectException(ConfigurationException::class);
        $this->expectExceptionMessage("{$linked} links outside the agent directory");
        Folder::load($this->dir);
    }

    public function testHiddenFilesAreLeftOutOfKnowledge(): void
    {
        $this->write('knowledge/.draft.md', "Not yet.\n");
        $this->write('knowledge/.git/notes.md', "Not a document.\n");
        $this->write('knowledge/__pycache__/notes.md', "Not a document.\n");
        $this->write('knowledge/guides/setup.md', "Plug it in.\n");
        $this->write('knowledge/guides/.draft.md', "Not yet.\n");
        $this->write('knowledge/guides/.git/notes.md', "Not a document.\n");

        self::assertSame(['guides/setup.md', 'pricing.md'], array_map(static fn ($document) => $document->source, Folder::load($this->dir)->knowledge));
    }

    public function testAnEditorsLockFileInSkillsAndSimulationsIsLeftOut(): void
    {
        $this->write('skills/.draft.md', "---\ndescription: Not yet\n---\nLater.\n");
        $this->write('simulations/calls.yaml', "- name: lunch\n  scenario: Order lunch.\n  assertion: Lunch is ordered.\n");
        $this->write('simulations/.draft.yaml', "- name: draft\n  scenario: Order lunch.\n  assertion: Lunch is ordered.\n");
        // What Emacs leaves beside a file with unsaved edits: a link to who is editing it.
        $this->link('skills/.#think.md', 'jean@laptop.4242:1732500000');
        $this->link('simulations/.#calls.yaml', 'jean@laptop.4242:1732500000');

        $folder = Folder::load($this->dir);

        self::assertSame('You are Jean.', $folder->instructions);
        self::assertSame(['think'], array_map(static fn ($skill) => $skill->name, $folder->skills));
        self::assertSame(['pricing.md'], array_map(static fn ($document) => $document->source, $folder->knowledge));
        self::assertSame(['lunch'], array_map(static fn ($simulation) => $simulation->name, $folder->simulations ?? []));
    }

    /**
     * @return iterable<string, array{string}>
     */
    public static function linksToNothing(): iterable
    {
        yield 'skill file' => ['skills/old.md'];
        yield 'file in a skill folder' => ['skills/report/old.txt'];
        yield 'knowledge document' => ['knowledge/old.md'];
        yield 'simulation file' => ['simulations/old.yaml'];
    }

    #[DataProvider('linksToNothing')]
    public function testALinkToNothingInAFolderIsRefusedAsOne(string $linked): void
    {
        $this->write('skills/report/SKILL.md', "---\ndescription: Write the report\n---\nWrite it.\n");
        $this->link($linked, 'gone');

        $this->expectException(ConfigurationException::class);
        $this->expectExceptionMessage("{$linked} is a link to nothing");
        Folder::load($this->dir);
    }

    public function testATopLevelFileLinkedToNothingIsNotThere(): void
    {
        $this->link('instructions.md', 'gone.md');
        $this->link('guardrail.md', 'gone.md');
        $this->link('knowledge/urls.yaml', 'gone.yaml');

        $folder = Folder::load($this->dir);

        self::assertSame(['', '', []], [$folder->instructions, $folder->guardrail, $folder->knowledgeUrls]);
        self::assertSame(['think'], array_map(static fn ($skill) => $skill->name, $folder->skills));
    }

    /**
     * Points $relative, under the agent directory, at $target, in place of whatever is there.
     */
    private function link(string $relative, string $target): void
    {
        $path = $this->dir . '/' . $relative;
        exec('rm -rf ' . escapeshellarg($path));
        if (!is_dir(dirname($path))) {
            mkdir(dirname($path), 0o777, true);
        }
        symlink($target, $path);
    }

    private function write(string $relative, string $contents): void
    {
        $path = $this->dir . '/' . $relative;
        if (!is_dir(dirname($path))) {
            mkdir(dirname($path), 0o777, true);
        }
        file_put_contents($path, $contents);
    }
}
