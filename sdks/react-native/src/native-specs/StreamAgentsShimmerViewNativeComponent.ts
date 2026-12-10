import { type CodegenTypes, codegenNativeComponent, type ColorValue, type HostComponent, type ViewProps } from "react-native";

export interface NativeProps extends ViewProps {
  baseColor?: ColorValue;
  duration?: CodegenTypes.WithDefault<CodegenTypes.Int32, 1200>;
  enabled?: CodegenTypes.WithDefault<boolean, true>;
  gradientColor?: ColorValue;
}

export default codegenNativeComponent<NativeProps>("StreamAgentsShimmerView") as HostComponent<NativeProps>;
