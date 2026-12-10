import type { MessageAttachment, MessageRole } from "@stream-io/stream-agents/chat";
import {
  attachmentDetails,
  attachmentDisplayName,
  fileTypeIcon,
  safeAttachmentUrl,
} from "@stream-io/stream-agents/react";
import { Image, Linking, Pressable, StyleSheet, Text, View } from "react-native";

import { useAIIcons } from "../icons";
import { primitives } from "../internal/tokens";
import { useAgentStrings } from "../strings";
import { useAgentTheme } from "../theme";

const open = (url: string) => {
  Linking.openURL(url).catch(() => undefined);
};

export type AIMessageAttachmentViewProps = {
  readonly attachment: MessageAttachment;
  /** Who sent it, which sets the side it leans to. */
  readonly role?: MessageRole | undefined;
};

/**
 * An attachment on a message: an image as a thumbnail, any other file, a sound or a video
 * included, with its type's icon, name, type and size. A file at a web URL opens in the browser
 * when tapped; an image doesn't open.
 */
export const AIMessageAttachmentView = ({ attachment, role = "assistant" }: AIMessageAttachmentViewProps) => {
  const strings = useAgentStrings();
  const { colors, message } = useAgentTheme();
  const styles = message?.attachment;
  const icons = useAIIcons();
  const { url } = attachment;
  const name = attachmentDisplayName(attachment, strings, url);
  // Only a web URL opens; anything else, such as a local file, a data URL or `javascript:`, doesn't.
  const webUrl = safeAttachmentUrl(url);

  if (attachment.kind === "image" && url) {
    return (
      <View
        accessibilityLabel={name}
        accessibilityRole="image"
        accessible
        style={[
          defaultStyles.image,
          { backgroundColor: message?.attachmentImagePlaceholder ?? colors.grey_whisper },
          styles?.image,
        ]}
        testID={`ai-message-attachment-${role}`}
      >
        <Image accessibilityIgnoresInvertColors resizeMode="cover" source={{ uri: url }} style={StyleSheet.absoluteFill} />
      </View>
    );
  }

  const details = attachmentDetails(attachment);
  const TypeIcon = icons[fileTypeIcon(attachment)];
  const content = (
    <>
      <View
        style={[
          defaultStyles.fileIcon,
          { backgroundColor: message?.attachmentIconBackground ?? colors.accent_blue },
          styles?.fileIcon,
        ]}
      >
        <TypeIcon color={message?.attachmentIcon ?? colors.white} size={20} />
      </View>
      <View style={defaultStyles.fileText}>
        <Text
          ellipsizeMode="middle"
          numberOfLines={1}
          style={[defaultStyles.fileName, { color: message?.attachmentName ?? colors.black }, styles?.fileName]}
        >
          {name}
        </Text>
        {details ? (
          <Text
            numberOfLines={1}
            style={[defaultStyles.fileDetails, { color: message?.attachmentDetails ?? colors.grey }, styles?.fileDetails]}
          >
            {details}
          </Text>
        ) : null}
      </View>
    </>
  );
  const fileStyle = [
    defaultStyles.file,
    {
      backgroundColor: message?.attachmentBackground ?? colors.white,
      borderColor: message?.attachmentBorder ?? colors.grey_gainsboro,
    },
    styles?.file,
  ];

  return webUrl ? (
    <Pressable
      accessibilityRole="link"
      onPress={() => open(webUrl)}
      style={({ pressed }) => [fileStyle, { opacity: pressed ? 0.7 : 1 }]}
      testID={`ai-message-attachment-${role}`}
    >
      {content}
    </Pressable>
  ) : (
    <View accessible style={fileStyle} testID={`ai-message-attachment-${role}`}>
      {content}
    </View>
  );
};

const defaultStyles = StyleSheet.create({
  // A 36 tile with a 20 icon, 8 padding, 10 apart, at most 280 wide.
  file: {
    alignItems: "center",
    borderRadius: 16,
    borderWidth: 1,
    flexDirection: "row",
    gap: 10,
    maxWidth: 280,
    padding: 8,
  },
  fileDetails: { fontSize: primitives.typographyFontSizeXs },
  fileIcon: {
    alignItems: "center",
    borderRadius: 8,
    height: 36,
    justifyContent: "center",
    width: 36,
  },
  fileName: { fontSize: primitives.typographyFontSizeSm, fontWeight: "600" },
  fileText: { flexShrink: 1 },
  image: { borderRadius: 16, height: 180, overflow: "hidden", width: 180 },
});
