module.exports = {
  dependency: {
    platforms: {
      android: {
        packageImportPath: "import io.getstream.agents.reactnative.StreamAgentsPackage;",
        packageInstance: "new StreamAgentsPackage()",
        // A custom CMakeLists, needed to compile the hand-written StreamAgentsPerfText shadow node
        // next to the codegen output. Listing the descriptors replaces the ones autolinking would
        // detect, so the codegen-generated StreamAgentsShimmerView descriptor has to be listed as well.
        cmakeListsPath: "src/main/jni/CMakeLists.txt",
        componentDescriptors: ["StreamAgentsShimmerViewComponentDescriptor", "StreamAgentsPerfTextComponentDescriptor"],
      },
    },
  },
};
