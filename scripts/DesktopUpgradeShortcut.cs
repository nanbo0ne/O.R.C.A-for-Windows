using System;
using System.Runtime.InteropServices;
using System.Runtime.InteropServices.ComTypes;
using System.Text;

namespace OrcaUpgradeQA
{
    [ComImport, Guid("00021401-0000-0000-C000-000000000046")]
    internal class ShellLink {}

    // IShellLinkW vtable through GetArguments. Never resolve or execute a link.
    [ComImport, InterfaceType(ComInterfaceType.InterfaceIsIUnknown),
     Guid("000214F9-0000-0000-C000-000000000046")]
    internal interface IWideLink
    {
        void GetPath([Out, MarshalAs(UnmanagedType.LPWStr)] StringBuilder path, int capacity, IntPtr data, uint flags);
        void GetIDList(out IntPtr id);
        void SetIDList(IntPtr id);
        void GetDescription([Out, MarshalAs(UnmanagedType.LPWStr)] StringBuilder value, int capacity);
        void SetDescription([MarshalAs(UnmanagedType.LPWStr)] string value);
        void GetWorkingDirectory([Out, MarshalAs(UnmanagedType.LPWStr)] StringBuilder value, int capacity);
        void SetWorkingDirectory([MarshalAs(UnmanagedType.LPWStr)] string value);
        void GetArguments([Out, MarshalAs(UnmanagedType.LPWStr)] StringBuilder args, int capacity);
    }

    public sealed class Shortcut
    {
        public string TargetPath { get; private set; }
        public string Arguments { get; private set; }
        public static Shortcut Read(string filename)
        {
            object link = new ShellLink();
            try
            {
                ((IPersistFile)link).Load(filename, 0); // STGM_READ
                var native = (IWideLink)link;
                var path = new StringBuilder(32768);
                var args = new StringBuilder(32768);
                native.GetPath(path, path.Capacity, IntPtr.Zero, 4); // SLGP_RAWPATH
                native.GetArguments(args, args.Capacity);
                return new Shortcut { TargetPath = path.ToString(), Arguments = args.ToString() };
            }
            finally { Marshal.FinalReleaseComObject(link); }
        }
    }
}
