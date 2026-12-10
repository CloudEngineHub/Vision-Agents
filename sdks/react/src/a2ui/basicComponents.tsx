// The basic catalog's components a person sees most, in Stream's look: the ones Stream has a
// component for are Stream's, rather than the A2UI elements themed. The rest of the catalog,
// its layouts and media, stays A2UI's own.
import {
  type ComponentPropsWithoutRef,
  type ComponentType,
  createContext,
  type CSSProperties,
  type KeyboardEvent,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useId,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import type { ReactA2uiComponentProps } from "@a2ui/react";
import type { ComponentContext } from "@a2ui/web_core";
import { isRecord, useIsomorphicLayoutEffect } from "@stream-io/stream-agents/react";
import {
  a2uiAccessibilityOf,
  A2UIEngineContext,
  choiceOptionsOf,
  errorsOf,
  followUpPlaceOf,
  keepSecretPath,
  textOf,
} from "@stream-io/stream-agents/react/a2ui";

import { useAIUIEntrance } from "../generative-ui/AIUIEntrance.js";
import { aiUILinkOpener } from "../generative-ui/AIUIHelpers.js";
import { aiUIMediaSource } from "../generative-ui/AIUIMedia.js";
import {
  IconCamera,
  IconCheckmark,
  IconEdit,
  IconExclamationCircleFill,
  IconImage,
  IconInfo,
  IconMute,
  IconPlus,
  IconRefresh,
  IconSend,
  IconXmark,
} from "../icons.js";
import { cx } from "../internal/utils.js";
import { AIMarkdown } from "../markdown/AIMarkdown.js";
import { useAgentStrings } from "../strings.js";
import type { WebA2UIEngine } from "./A2UIRenderer.js";
import { UIButton, UICheckbox, UIFieldError, UITextInput } from "./controls.js";

/** The engine of the surfaces below, as this package draws them. */
const useWebA2UIEngine = () => useContext(A2UIEngineContext) as WebA2UIEngine | undefined;

// Whether a Text is the label of a Button, where it shows as words rather than as Markdown.
const A2UILabelContext = createContext(false);

type Weighted = { accessibility?: unknown; weight?: unknown };

// A part's flex weight in its Row or Column, as the A2UI elements apply theirs.
const weightOf = ({ weight }: Weighted): CSSProperties | undefined =>
  typeof weight === "number" ? { flex: weight } : undefined;

type Accessibility = {
  "aria-description"?: string;
  "aria-hidden"?: boolean;
  "aria-label"?: string;
  "aria-live"?: "assertive" | "polite";
};

// What the agent tells assistive technology about a part, with its `accessibility`, as the A2UI
// elements tell it: what to call it, what more to say about it, whether to announce its changes,
// and whether to leave it out.
const accessibilityOf = ({ accessibility }: Weighted): Accessibility => {
  const { description, hidden, label, live } = a2uiAccessibilityOf(accessibility);
  return {
    ...(label ? { "aria-label": label } : {}),
    ...(description ? { "aria-description": description } : {}),
    ...(live ? { "aria-live": live } : {}),
    ...(hidden ? { "aria-hidden": true } : {}),
  };
};

// A part that comes in when it shows, carrying its weight and what the agent tells assistive
// technology about it: the props of its element, and the scope of what shows with it.
const usePart = (props: Weighted) => {
  const { props: entrance, scope } = useAIUIEntrance();
  return {
    part: {
      ...entrance,
      ...accessibilityOf(props),
      style: { ...entrance.style, ...weightOf(props) },
    },
    scope,
  };
};

type Checked = { isValid?: unknown; validationErrors?: unknown };

// What a part's checks found, under it.
const Problems = ({ errors, id }: { errors: string[]; id: string }) =>
  errors.length ? (
    <UIFieldError
      className="str-agents__a2ui-problems"
      id={id}
      role="alert"
      text={errors.join(" ")}
    />
  ) : null;

type ButtonProps = Checked &
  Weighted & {
    action?: unknown;
    child?: unknown;
    variant?: unknown;
  };

/**
 * A2UI's Button as Stream's: primary for the main call to action, and borderless as a ghost
 * button in the accent colour, which the spec means to read as a link, as it does on iOS.
 */
export const A2UIButton = ({
  buildChild,
  context,
  props,
}: ReactA2uiComponentProps<ButtonProps>) => {
  const { part, scope } = usePart(props);
  const isDisabled = props.isValid === false;
  const followUp = props.variant === "borderless" ? followUpPlaceOf(context) : undefined;
  const look =
    props.variant === "primary"
      ? ({ appearance: "solid", variant: "primary" } as const)
      : props.variant === "borderless"
        ? ({ appearance: "ghost", variant: "primary" } as const)
        : ({ appearance: "outline", variant: "secondary" } as const);
  return (
    <UIButton
      {...look}
      {...part}
      className={cx(
        "str-agents__a2ui-button",
        `str-agents__a2ui-button--${
          props.variant === "primary" || props.variant === "borderless" ? props.variant : "default"
        }`,
        followUp && "str-agents__a2ui-button--follow-up",
        followUp === "after" && "str-agents__a2ui-button--follow-up-after",
        part.className,
      )}
      disabled={isDisabled}
      onClick={() => {
        if (!isDisabled && typeof props.action === "function") props.action();
      }}
      size="md"
    >
      <A2UILabelContext.Provider value>
        {scope(typeof props.child === "string" ? buildChild(props.child) : null)}
      </A2UILabelContext.Provider>
    </UIButton>
  );
};

type CardProps = Weighted & { child?: unknown };

/** A2UI's Card: a box of its own in the reply, as Stream's cards are. */
export const A2UICard = ({ buildChild, props }: ReactA2uiComponentProps<CardProps>) => {
  const { part, scope } = usePart(props);
  return (
    <div
      {...part}
      className={cx("str-agents__a2ui-card", part.className)}
      role={part["aria-label"] ? "group" : undefined}
    >
      {scope(typeof props.child === "string" ? buildChild(props.child) : null)}
    </div>
  );
};

type TextProps = Weighted & { text?: unknown; variant?: unknown };

/**
 * A2UI's Text: Markdown rendered as replies' is, or a caption. Its links open the
 * way the host allows, since the agent writes them, rather than wherever they point. As a
 * Button's label it is the button's words.
 */
export const A2UIText = ({ props }: ReactA2uiComponentProps<TextProps>) =>
  useContext(A2UILabelContext) ? (
    <span className="str-agents__a2ui-text str-agents__a2ui-text--label">
      {textOf(props.text)}
    </span>
  ) : (
    <A2UITextPart {...props} />
  );

// A Text that is a part of its own, coming in when it shows.
const A2UITextPart = (props: TextProps) => {
  const engine = useWebA2UIEngine();
  const { part } = usePart(props);
  const text = textOf(props.text);
  const variant = typeof props.variant === "string" ? props.variant : "body";
  const classes = cx(
    "str-agents__a2ui-text",
    `str-agents__a2ui-text--${variant}`,
    part.className,
  );
  // A generic element can't be named, so a Text the agent names is a group.
  const role = part["aria-label"] ? "group" : undefined;
  if (variant === "caption") {
    return (
      <p {...part} className={classes} role={role}>
        {text}
      </p>
    );
  }
  const follow = aiUILinkOpener(engine?.host);
  return (
    <div
      {...part}
      className={classes}
      onAuxClickCapture={follow}
      onClickCapture={follow}
      role={role}
    >
      <AIMarkdown>{text}</AIMarkdown>
    </div>
  );
};

type TextFieldProps = Checked &
  Weighted & {
    label?: unknown;
    placeholder?: unknown;
    setValue?: unknown;
    value?: unknown;
    variant?: unknown;
  };

/** A2UI's TextField as Stream's text input, or a text area for long text. */
export const A2UITextField = ({ context, props }: ReactA2uiComponentProps<TextFieldProps>) => {
  // What names and describes the field goes on its input; the rest on the part.
  const {
    part: { "aria-description": description, "aria-label": name, ...part },
  } = usePart(props);
  const named = { "aria-description": description, "aria-label": name };
  const id = useId();
  const problemsId = `${id}-problems`;
  const errors = errorsOf(props);
  const label = textOf(props.label);
  const placeholder = textOf(props.placeholder) || undefined;
  const value = textOf(props.value);
  const change = (next: string) => {
    if (typeof props.setValue === "function") props.setValue(next);
  };
  // What an obscured field holds, such as a password, never reaches the agent: where it writes,
  // as it resolved here, such as in a list's row, is kept from it.
  const written: unknown = context.componentModel.properties.value;
  const secretPath =
    props.variant === "obscured" && isRecord(written) && typeof written["@path"] === "string"
      ? context.dataContext.resolvePath(written["@path"])
      : undefined;
  const { surface } = context.dataContext;
  useIsomorphicLayoutEffect(() => {
    if (secretPath && surface) keepSecretPath(surface, secretPath);
  }, [secretPath, surface]);
  const field =
    props.variant === "longText" ? (
      <div
        className={cx(
          "str-agents__ui-text-input",
          errors.length > 0 && "str-agents__ui-text-input--error",
        )}
      >
        {label && (
          <label className="str-agents__ui-text-input__label" htmlFor={id}>
            {label}
          </label>
        )}
        <div className="str-agents__ui-text-input__wrapper str-agents__ui-text-input__wrapper--outline">
          <div className="str-agents__ui-text-input__control-row">
            <textarea
              {...named}
              aria-describedby={errors.length ? problemsId : undefined}
              aria-invalid={errors.length > 0}
              className="str-agents__ui-text-input__input str-agents__a2ui-text-field__long"
              id={id}
              onChange={(event) => change(event.target.value)}
              placeholder={placeholder}
              rows={3}
              value={value}
            />
          </div>
        </div>
      </div>
    ) : (
      <UITextInput
        {...named}
        aria-describedby={errors.length ? problemsId : undefined}
        error={errors.length > 0}
        id={id}
        label={label || undefined}
        onChange={(event) => change(event.target.value)}
        placeholder={placeholder}
        type={
          props.variant === "number"
            ? "number"
            : props.variant === "obscured"
              ? "password"
              : "text"
        }
        value={value}
      />
    );
  return (
    <div {...part} className={cx("str-agents__a2ui-text-field", part.className)}>
      {field}
      <Problems errors={errors} id={problemsId} />
    </div>
  );
};

type ChoicePickerProps = Checked &
  Weighted & {
    displayStyle?: unknown;
    filterable?: unknown;
    label?: unknown;
    options?: unknown;
    setValue?: unknown;
    value?: unknown;
    variant?: unknown;
  };

/**
 * A2UI's ChoicePicker: Stream's check marks, or chips as Stream's buttons, choosing one option
 * or several. A filterable one has a search field above its options.
 */
export const A2UIChoicePicker = ({
  props,
}: ReactA2uiComponentProps<ChoicePickerProps>) => {
  const strings = useAgentStrings();
  const { part } = usePart(props);
  const id = useId();
  const [filter, setFilter] = useState("");
  const errors = errorsOf(props);
  const label = textOf(props.label);
  const isMultiple = props.variant === "multipleSelection";
  const isChips = props.displayStyle === "chips";
  const selected = Array.isArray(props.value)
    ? props.value.filter((value): value is string => typeof value === "string")
    : typeof props.value === "string"
      ? [props.value]
      : [];
  const toggle = (value: string) => {
    if (typeof props.setValue !== "function") return;
    if (!isMultiple) props.setValue([value]);
    else if (selected.includes(value))
      props.setValue(selected.filter((chosen) => chosen !== value));
    else props.setValue([...selected, value]);
  };
  const needle = filter.trim().toLowerCase();
  const options = choiceOptionsOf(props.options).filter(
    (option) =>
      props.filterable !== true ||
      needle === "" ||
      option.label.toLowerCase().includes(needle),
  );
  return (
    <div
      {...part}
      aria-describedby={errors.length ? `${id}-problems` : undefined}
      aria-labelledby={label && !part["aria-label"] ? `${id}-label` : undefined}
      className={cx("str-agents__a2ui-choice-picker", part.className)}
      role={isMultiple || isChips ? "group" : "radiogroup"}
    >
      {label && (
        <div className="str-agents__a2ui-choice-picker__label" id={`${id}-label`}>
          {label}
        </div>
      )}
      {props.filterable === true && (
        <UITextInput
          aria-label={strings.search}
          className="str-agents__a2ui-choice-picker__filter"
          onChange={(event) => setFilter(event.target.value)}
          placeholder={strings.search}
          type="search"
          value={filter}
        />
      )}
      {isChips ? (
        <div className="str-agents__a2ui-choice-picker__chips">
          {options.map((option) => {
            const isSelected = selected.includes(option.value);
            return (
              <UIButton
                appearance="ghost"
                aria-pressed={isSelected}
                className={cx("str-agents__a2ui-chip", isSelected && "str-agents__a2ui-chip--selected")}
                key={option.value}
                onClick={() => toggle(option.value)}
                size="sm"
                variant="secondary"
              >
                {option.label}
              </UIButton>
            );
          })}
        </div>
      ) : (
        <div className="str-agents__a2ui-choice-picker__options">
          {options.map((option) => {
            const isSelected = selected.includes(option.value);
            return (
              <label className="str-agents__a2ui-choice-picker__option" key={option.value}>
                <input
                  checked={isSelected}
                  className="str-agents__a2ui-choice-picker__input"
                  name={isMultiple ? undefined : id}
                  onChange={() => toggle(option.value)}
                  type={isMultiple ? "checkbox" : "radio"}
                  value={option.value}
                />
                <UICheckbox aria-hidden checked={isSelected} />
                <span>{option.label}</span>
              </label>
            );
          })}
        </div>
      )}
      <Problems errors={errors} id={`${id}-problems`} />
    </div>
  );
};

// The A2UI icons the package draws.
const STREAM_ICONS: Record<string, ComponentType<ComponentPropsWithoutRef<"svg">>> = {
  add: IconPlus,
  camera: IconCamera,
  check: IconCheckmark,
  close: IconXmark,
  edit: IconEdit,
  error: IconExclamationCircleFill,
  info: IconInfo,
  photo: IconImage,
  refresh: IconRefresh,
  send: IconSend,
  volumeMute: IconMute,
  volumeOff: IconMute,
};

// The names A2UI's own Icon gives these in the Material icon fonts.
const FONT_NAMES: Record<string, string> = {
  favoriteOff: "favorite_border",
  play: "play_arrow",
  rewind: "fast_rewind",
  starOff: "star_border",
};

// The agent names an icon, so a name such as `constructor` must not find what every object has.
const ownOf = <T,>(record: Readonly<Record<string, T>> | undefined, name: string): T | undefined =>
  record && Object.hasOwn(record, name) ? record[name] : undefined;

const fontNameOf = (name: string) =>
  ownOf(FONT_NAMES, name) ?? name.replace(/[A-Z]/g, (letter) => `_${letter.toLowerCase()}`);

// What a screen reader says for an icon, from its name: `shoppingCart` is "shopping cart".
const wordsOf = (name: string) => name.replace(/([a-z])([A-Z])/g, "$1 $2").toLowerCase();

type IconProps = Weighted & { name?: unknown };

/**
 * A2UI's Icon: the app's own for its name, else the package's, else the icon font the app loads, if
 * it said which. An icon none of them draws takes its place but shows nothing, rather than its
 * name as words. An icon the agent draws as an SVG path shows as it.
 */
export const A2UIIcon = ({ props }: ReactA2uiComponentProps<IconProps>) => {
  const engine = useWebA2UIEngine();
  const { part } = usePart(props);
  const classes = cx("str-agents__a2ui-icon", part.className);
  const { name } = props;
  if (typeof name === "object" && name !== null && "svgPath" in name) {
    const { svgPath } = name as { svgPath?: unknown };
    // A drawn icon says nothing unless the agent named it.
    const spoken = part["aria-label"]
      ? { role: "img" }
      : { "aria-hidden": part["aria-hidden"] ?? true };
    return (
      <svg
        {...part}
        {...spoken}
        className={classes}
        focusable={false}
        viewBox="0 0 24 24"
      >
        <path d={textOf(svgPath)} />
      </svg>
    );
  }
  const iconName = textOf(name);
  const Drawn: ComponentType<ComponentPropsWithoutRef<"svg">> | undefined =
    ownOf(engine?.icons, iconName) ?? ownOf(STREAM_ICONS, iconName);
  // Called what the agent named it, else its name in words.
  const label = { "aria-label": part["aria-label"] ?? wordsOf(iconName), role: "img" };
  if (Drawn) {
    return (
      <span {...part} {...label} className={classes}>
        <Drawn aria-hidden />
      </span>
    );
  }
  return (
    <span {...part} {...label} className={classes}>
      {engine?.iconFont && (
        <span
          aria-hidden
          className="str-agents__a2ui-icon__glyph"
          style={{ fontFamily: engine.iconFont }}
        >
          {fontNameOf(iconName)}
        </span>
      )}
    </span>
  );
};

type ModalProps = Weighted & { content: string; trigger: string };

// The type of a component of the surface, following it: an agent may write a component after
// the one that names it.
const useComponentType = (context: ComponentContext, id: string) => {
  const components = context.surfaceComponents;
  const subscribe = useCallback(
    (onChange: () => void) => {
      const created = components.onCreated.subscribe(onChange);
      const deleted = components.onDeleted.subscribe(onChange);
      return () => {
        created.unsubscribe();
        deleted.unsubscribe();
      };
    },
    [components],
  );
  return useSyncExternalStore(subscribe, () => components.get(id)?.type);
};

/**
 * A Modal that opens as a dialog: focus moves into it and stays there while it is open, Escape
 * and the backdrop close it, focus goes back to what opened it, and it shows above everything,
 * whatever the reply's layout. A tap on its trigger opens it, and a Button's own action still
 * runs; another trigger opens from the keyboard too.
 */
export const A2UIModal = ({
  buildChild,
  context,
  props,
}: ReactA2uiComponentProps<ModalProps>) => {
  const strings = useAgentStrings();
  const dialog = useRef<HTMLDialogElement>(null);
  const [isOpen, setOpen] = useState(false);
  useEffect(() => {
    const element = dialog.current;
    if (!element || isOpen === element.open) return;
    if (isOpen) {
      if (typeof element.showModal === "function") element.showModal();
      else element.setAttribute("open", "");
    } else if (typeof element.close === "function") element.close();
    else element.removeAttribute("open");
  }, [isOpen]);
  // The trigger as the agent named it: `props` has it as the node it rendered.
  const { trigger } = context.componentModel.properties;
  const opensItself =
    useComponentType(context, typeof trigger === "string" ? trigger : "") === "Button";
  const open = () => setOpen(true);
  return (
    <>
      <div
        className="str-agents__a2ui-modal__trigger"
        onClickCapture={open}
        {...(opensItself
          ? {}
          : {
              onKeyDown: (event: KeyboardEvent) => {
                if (event.key !== "Enter" && event.key !== " ") return;
                event.preventDefault();
                open();
              },
              role: "button",
              tabIndex: 0,
            })}
      >
        {buildChild(props.trigger)}
      </div>
      <dialog
        {...accessibilityOf(props)}
        className="str-agents__a2ui-modal"
        onCancel={(event) => {
          event.preventDefault();
          setOpen(false);
        }}
        onClick={(event) => {
          if (event.target === event.currentTarget) setOpen(false);
        }}
        onClose={() => setOpen(false)}
        ref={dialog}
      >
        <div className="str-agents__a2ui-modal__content">
          <button
            aria-label={strings.close}
            className="str-agents__a2ui-modal__close"
            onClick={() => setOpen(false)}
            type="button"
          >
            ×
          </button>
          {isOpen && buildChild(props.content)}
        </div>
      </dialog>
    </>
  );
};

/** The basic catalog's components drawn here, by their A2UI type. */
type ImageProps = Weighted & {
  description?: unknown;
  fit?: unknown;
  url?: unknown;
  variant?: unknown;
};

const FITS: Record<string, string> = { scaleDown: "scale-down" };

/**
 * A2UI's Image, loading only what the renderer's `mediaUrl` allows, before it draws, so an
 * image the agent links to never reaches what the app doesn't want it to.
 */
export const A2UIImage = ({ props }: ReactA2uiComponentProps<ImageProps>) => {
  const { part } = usePart(props);
  const engine = useWebA2UIEngine();
  const src = aiUIMediaSource(props.url, engine?.mediaURL);
  const variant = typeof props.variant === "string" ? props.variant : "default";
  const fit = typeof props.fit === "string" ? (ownOf(FITS, props.fit) ?? props.fit) : "cover";
  if (!src) return null;
  return (
    <img
      {...part}
      alt={textOf(props.description)}
      className={cx("str-agents__a2ui-image", `str-agents__a2ui-image--${variant}`)}
      src={src}
      style={{ ...part.style, objectFit: fit as CSSProperties["objectFit"] }}
    />
  );
};

type VideoProps = Weighted & { posterUrl?: unknown; url?: unknown };

/** A2UI's Video, loading only what the renderer's `mediaUrl` allows. */
export const A2UIVideo = ({ props }: ReactA2uiComponentProps<VideoProps>) => {
  const { part } = usePart(props);
  const engine = useWebA2UIEngine();
  const src = aiUIMediaSource(props.url, engine?.mediaURL);
  const poster = aiUIMediaSource(props.posterUrl, engine?.mediaURL);
  if (!src) return null;
  return (
    <video
      {...part}
      className="str-agents__a2ui-video"
      controls
      poster={poster}
      preload="metadata"
      src={src}
    />
  );
};

type AudioPlayerProps = Weighted & { description?: unknown; url?: unknown };

/** A2UI's AudioPlayer, loading only what the renderer's `mediaUrl` allows. */
export const A2UIAudioPlayer = ({ props }: ReactA2uiComponentProps<AudioPlayerProps>) => {
  const { part } = usePart(props);
  const engine = useWebA2UIEngine();
  const src = aiUIMediaSource(props.url, engine?.mediaURL);
  if (!src) return null;
  const description = textOf(props.description);
  return (
    <div {...part} className="str-agents__a2ui-audio-player">
      {description && (
        <div className="str-agents__a2ui-audio-player__description">{description}</div>
      )}
      <audio
        aria-label={description || undefined}
        controls
        preload="metadata"
        src={src}
      />
    </div>
  );
};

export const STREAM_BASIC_COMPONENTS: Record<
  string,
  (props: ReactA2uiComponentProps<never>) => ReactNode
> = {
  AudioPlayer: A2UIAudioPlayer,
  Button: A2UIButton,
  Card: A2UICard,
  ChoicePicker: A2UIChoicePicker,
  Icon: A2UIIcon,
  Image: A2UIImage,
  Modal: A2UIModal,
  Text: A2UIText,
  TextField: A2UITextField,
  Video: A2UIVideo,
};
