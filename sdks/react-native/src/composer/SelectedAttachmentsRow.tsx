import { isImageAttachment } from "@stream-io/stream-agents/react";
import { useMemo } from "react";
import { Image, Pressable, ScrollView, StyleSheet, View } from "react-native";
import Animated, { FadeIn, FadeOut, LinearTransition } from "react-native-reanimated";

import { Close } from "../internal/icons/Close";
import { AIMessageAttachmentView } from "../message/AIMessageAttachmentView";
import { useAgentStrings } from "../strings";
import { useAgentTheme } from "../theme";
import type { ComposerAttachment } from "./MessageComposerState";

// An attachment without a type is a photo, as the pickers give them.
const isImage = (attachment: ComposerAttachment) => isImageAttachment(attachment.mimeType);

export type SelectedAttachmentsRowProps = {
  readonly attachments: readonly ComposerAttachment[];
  readonly onRemove: (id: string) => void;
};

/**
 * The photos picked for the next question as thumbnails, scrolling sideways, and any other file
 * with its name, type and size, each with a button that removes it.
 */
export const SelectedAttachmentsRow = ({ attachments, onRemove }: SelectedAttachmentsRowProps) => {
  const strings = useAgentStrings();
  const {
    colors: { white },
    composer: { mediaPreviewContentContainerStyle, mediaPreviewImage, mediaPreviewRemoveButton, mediaPreviewStyle },
  } = useAgentTheme();
  const styles = useStyles();

  if (!attachments.length) {
    return null;
  }

  return (
    <ScrollView
      contentContainerStyle={[styles.mediaPreviewContentContainerStyle, mediaPreviewContentContainerStyle]}
      horizontal={true}
      style={[styles.mediaPreviewStyle, mediaPreviewStyle]}
    >
      {attachments.map((attachment) => {
        const name = attachment.name || (isImage(attachment) ? strings.image : strings.unknownFileName);
        return (
          <Animated.View
            entering={FadeIn.duration(150)}
            exiting={FadeOut.duration(150)}
            key={attachment.id}
            layout={LinearTransition.duration(150)}
          >
            {isImage(attachment) ? (
              <Image
                accessibilityLabel={name}
                height={100}
                source={{ uri: attachment.uri }}
                style={[styles.mediaPreviewImage, mediaPreviewImage]}
                width={100}
              />
            ) : (
              // Anything else, such as a video, can't show in an `Image`, so it shows as a file.
              <View style={styles.mediaPreviewFile}>
                <AIMessageAttachmentView
                  attachment={{
                    extraData: {},
                    kind: "file",
                    mimeType: attachment.mimeType,
                    name: attachment.name,
                    size: attachment.size,
                    url: attachment.uri,
                  }}
                  role="user"
                />
              </View>
            )}
            <Pressable
              accessibilityLabel={strings.removeAttachment(name)}
              accessibilityRole="button"
              hitSlop={8}
              onPress={() => onRemove(attachment.id)}
              style={[styles.mediaPreviewRemoveButton, mediaPreviewRemoveButton]}
            >
              <Close pathFill={white} />
            </Pressable>
          </Animated.View>
        );
      })}
    </ScrollView>
  );
};

const useStyles = () => {
  const { colors } = useAgentTheme();

  return useMemo(
    () =>
      StyleSheet.create({
        mediaPreviewStyle: {
          width: "100%",
        },
        mediaPreviewContentContainerStyle: { flexGrow: 1, paddingBottom: 8 },
        mediaPreviewImage: { borderRadius: 12, marginRight: 8 },
        mediaPreviewFile: { height: 100, justifyContent: "center", marginRight: 8, width: 220 },
        mediaPreviewRemoveButton: {
          position: "absolute",
          top: 8,
          right: 12,
          backgroundColor: colors.overlay,
          borderRadius: 24,
        },
      }),
    [colors.overlay],
  );
};
