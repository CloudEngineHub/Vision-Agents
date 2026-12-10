// The surfaces of one reply, fed its messages as the agent writes them, and what the person does
// in them, sent to the agent.
import { type ActionPayload, type ComponentApi, MessageProcessor, type SurfaceModel } from "@a2ui/web_core";

import { aiUIWords, withoutSecretValues } from "../generative-ui/helpers.js";
import { isRecord } from "../internal/values.js";
import type { A2UIEngine } from "./engine.js";
import { type A2UIError, errorOf, type RendererError } from "./errors.js";
import { secretContextKeysOf, secretPathsOf, secretValuesOf, withoutPaths } from "./secrets.js";
import { a2uiMessagesIn, normalizeA2UIMessage } from "./stream.js";

/**
 * The surfaces of one reply: its own processor, fed the messages of its document as they
 * complete. Messages that changed, rather than grew, start its surfaces again.
 */
export class A2UIReplyState {
  isStreaming = false;

  private applied: string[] = [];
  private readonly engine: A2UIEngine;
  private listeners = new Set<() => void>();
  private readonly messageId: string;
  private processor: MessageProcessor<ComponentApi>;
  private reported = new Set<string>();
  private shown: SurfaceModel<ComponentApi>[] = [];
  private showedNothing = false;
  private stopWatching: () => void;

  constructor(engine: A2UIEngine, messageId: string) {
    this.engine = engine;
    this.messageId = messageId;
    this.processor = this.makeProcessor();
    this.stopWatching = this.watch();
  }

  /** The reply's surfaces, in the order the agent made them. */
  surfaces = (): SurfaceModel<ComponentApi>[] => this.shown;

  subscribe = (listener: () => void) => {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  };

  /** Applies the messages of `source` not applied yet. */
  update(source: string, isStreaming: boolean) {
    this.isStreaming = isStreaming;
    const messages = a2uiMessagesIn(source);
    const grew =
      messages.length >= this.applied.length &&
      this.applied.every((message, index) => messages[index] === message);
    if (!grew) {
      this.stopWatching();
      this.processor.dispose();
      this.processor = this.makeProcessor();
      this.stopWatching = this.watch();
      this.applied = [];
    }
    for (const raw of messages.slice(this.applied.length)) {
      let json: unknown;
      try {
        json = JSON.parse(raw);
      } catch {
        json = undefined;
      }
      if (!isRecord(json)) {
        this.report({ code: "VALIDATION_FAILED", message: "A message isn’t a JSON object" });
        continue;
      }
      this.feed(normalizeA2UIMessage(json, this.engine.catalogId));
    }
    this.applied = messages;
    this.refresh();
    // A finished reply that made no surface shows its text, which the host shows when asked
    // again: it asked before these messages were applied.
    const showsNothing = !isStreaming && this.shown.length === 0;
    if (showsNothing !== this.showedNothing) {
      this.showedNothing = showsNothing;
      this.engine.host.refresh();
    }
  }

  dispose() {
    this.stopWatching();
    this.processor.dispose();
    this.listeners.clear();
  }

  // Feeds a message to the processor. A batch of components that one bad component spoils is
  // fed again a component at a time, so the rest show, as they would while being written.
  private feed(message: Record<string, unknown>) {
    const errors = this.processor.processMessagesWithErrors(message as never);
    const reported = errors.length ? (this.oneAtATime(message) ?? errors) : errors;
    for (const { error } of reported) this.report(errorOf(error as RendererError));
  }

  // The components of a message one at a time, with what goes wrong with each, or `undefined`
  // when the message has no batch of them to feed again. A surface made with components is made
  // before they are added, and stays when they fail, so they are added to it.
  private oneAtATime(message: Record<string, unknown>) {
    const { createSurface, updateComponents } = message;
    const batch = isRecord(updateComponents)
      ? updateComponents
      : isRecord(createSurface)
        ? createSurface
        : undefined;
    if (!batch || !Array.isArray(batch.components) || batch.components.length < 2) {
      return undefined;
    }
    const { surfaceId } = batch;
    if (
      batch === createSurface &&
      (typeof surfaceId !== "string" || !this.processor.model.getSurface(surfaceId))
    ) {
      return undefined;
    }
    return batch.components.flatMap((component: unknown) =>
      this.processor.processMessagesWithErrors({
        updateComponents: { components: [component], surfaceId },
        version: message.version,
      } as never),
    );
  }

  private makeProcessor() {
    return new MessageProcessor<ComponentApi>(this.engine.catalogs(), (action) => this.act(action));
  }

  // Tells the agent what the person did, as StreamChatA2UI does: their message says what the
  // button they tapped says, else the event's name as words, never the words the agent gave the
  // action, which could say something the button doesn't; those go along as `userMessage`. So
  // does the surface's data model when the agent asked for it. What the person typed into an
  // obscured field goes nowhere: not in the context, the message, the button's words nor the
  // data model.
  private act(action: ActionPayload) {
    const surface = this.processor.model.getSurface(action.surfaceId);
    const paths = secretPathsOf(surface);
    const secrets = secretValuesOf(surface);
    const context = withoutSecretValues(action.context ?? {}, secrets) as Record<string, unknown>;
    for (const key of secretContextKeysOf(surface, action.sourceComponentId)) delete context[key];
    const userMessage =
      typeof action.userMessage === "string"
        ? withoutSecretValues(action.userMessage, secrets).trim()
        : "";
    const dataModel = surface?.sendDataModel
      ? withoutSecretValues(withoutPaths(surface.dataModel.get("/"), paths), secrets)
      : undefined;
    const words = aiUIWords(action.name) || action.name;
    const said = withoutSecretValues(this.buttonText(surface, action) ?? "", secrets).trim();
    void this.engine.host.send({
      format: "a2ui",
      label: said || withoutSecretValues(words, secrets),
      messageId: this.messageId,
      name: action.name,
      payload: {
        context,
        sourceComponentId: action.sourceComponentId,
        surfaceId: action.surfaceId,
        ...(userMessage ? { userMessage } : {}),
        ...(dataModel !== undefined ? { dataModel } : {}),
      },
    });
  }

  // What the button the person tapped says: its Text child, written or bound to the data model.
  private buttonText(surface: SurfaceModel<ComponentApi> | undefined, action: ActionPayload) {
    const components = surface?.componentsModel;
    const child: unknown = components?.get(action.sourceComponentId)?.properties.child;
    if (typeof child !== "string") return undefined;
    const text: unknown = components?.get(child)?.properties.text;
    const shown =
      isRecord(text) && typeof text["@path"] === "string" && text["@path"].startsWith("/")
        ? (surface?.dataModel.get(text["@path"]) as unknown)
        : text;
    return typeof shown === "string" && shown.trim() !== "" ? shown.trim() : undefined;
  }

  private watch() {
    const subscriptions = [
      this.processor.onSurfaceCreated(() => this.refresh()),
      this.processor.onSurfaceDeleted(() => this.refresh()),
      this.processor.model.onError.subscribe((error) =>
        this.report(errorOf(error as RendererError)),
      ),
    ];
    return () => subscriptions.forEach((subscription) => subscription.unsubscribe());
  }

  private refresh() {
    const surfaces = [...this.processor.getSurfaces().values()];
    if (
      surfaces.length === this.shown.length &&
      surfaces.every((surface, index) => surface === this.shown[index])
    ) {
      return;
    }
    this.shown = surfaces;
    this.listeners.forEach((listener) => listener());
  }

  // Each error once: a reply's messages are fed again as it streams, and the processor tells
  // the same error both as it fails a message, with the place in it, and to the surface.
  private report(error: A2UIError) {
    const key = [error.code, error.message, error.surfaceId].join("\u0000");
    if (this.reported.has(key)) return;
    this.reported.add(key);
    this.engine.report(error, this.messageId);
  }
}
