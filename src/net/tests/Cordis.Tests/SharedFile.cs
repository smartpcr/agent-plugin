// -----------------------------------------------------------------------
// <copyright file="SharedFile.cs" company="Smartpcr">
//     Copyright (c) Smartpcr. All rights reserved.
// </copyright>
// -----------------------------------------------------------------------

namespace Cordis.Tests;

/// <summary>Reads files that the code under test may be replacing at the same time.</summary>
public static class SharedFile
{
    /// <summary>
    /// Reads a file's text, sharing read, write and delete. A rename over the file holds it with
    /// delete access until it completes; on Windows, <see cref="File.ReadAllText(string)"/> does
    /// not share delete and fails with a sharing violation during that window.
    /// </summary>
    /// <param name="path">The file to read.</param>
    /// <returns>The file's text.</returns>
    public static string ReadAllText(string path)
    {
        using var stream = new FileStream(path, FileMode.Open, FileAccess.Read, FileShare.ReadWrite | FileShare.Delete);
        using var reader = new StreamReader(stream);
        return reader.ReadToEnd();
    }
}
